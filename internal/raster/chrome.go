package raster

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/net/websocket"

	"newton/internal/domain"
	"newton/internal/ports"
)

// ChromeVersionPrefix names the backend in a manifest before the browser's own
// version is known.
const ChromeVersionPrefix = "chrome/"

// Chrome is the optional headless-browser backend (§11.1, U1). It launches one
// browser for the render, then reuses the page for every frame. A Chrome
// auto-update shows up as a changed manifest tool identity.
type Chrome struct {
	path string

	mu        sync.Mutex
	cmd       *exec.Cmd
	ws        *websocket.Conn
	client    *cdpClient
	session   string
	version   string
	userDir   string
	htmlPath  string
	tempDir   string
	width     int
	height    int
	assetsKey string
	closed    bool
}

var _ ports.Renderer = (*Chrome)(nil)

// NewChrome returns a Chrome renderer for an explicit executable path. An empty
// path is discovered from NEWTON_CHROME or PATH.
func NewChrome(path string) (*Chrome, error) {
	if strings.TrimSpace(path) == "" {
		path = strings.TrimSpace(os.Getenv("NEWTON_CHROME"))
	}
	if path == "" {
		for _, candidate := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "chrome"} {
			if found, err := exec.LookPath(candidate); err == nil {
				path = found
				break
			}
		}
	}
	if path == "" {
		return nil, domain.E(domain.CodeToolMissing, "headless Chrome was not found").
			WithHint("install Chrome/Chromium, set render.chrome_path in config.toml, or use render.raster = \"canvas\"")
	}
	if _, err := os.Stat(path); err != nil {
		return nil, domain.E(domain.CodeToolMissing, "chrome executable %s is not readable", path).WithCause(err)
	}
	version := "unknown"
	if out, err := exec.Command(path, "--version").Output(); err == nil {
		version = strings.TrimSpace(string(out))
	}
	return &Chrome{path: path, version: version}, nil
}

// Name returns "chrome/<browser version>".
func (c *Chrome) Name() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.version == "" {
		return ChromeVersionPrefix + "unknown"
	}
	return ChromeVersionPrefix + c.version
}

// Close stops the browser and removes its temporary profile.
func (c *Chrome) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closeLocked()
}

// closeLocked releases the browser. The caller holds c.mu.
func (c *Chrome) closeLocked() error {
	c.closed = true
	if c.ws != nil {
		_ = c.ws.Close()
		c.ws = nil
	}
	if c.cmd != nil && c.cmd.Process != nil {
		_ = c.cmd.Process.Kill()
		waited := make(chan struct{})
		go func(cmd *exec.Cmd, done chan struct{}) {
			_ = cmd.Wait()
			close(done)
		}(c.cmd, waited)
		select {
		case <-waited:
		case <-time.After(5 * time.Second):
			// A browser that will not reap must not hold the command open.
		}
		c.cmd = nil
	}
	if c.tempDir != "" {
		_ = os.RemoveAll(c.tempDir)
		c.tempDir = ""
	}
	return nil
}

// Render paints one frame in the open browser.
func (c *Chrome) Render(ctx context.Context, plan domain.FramePlan, assets map[string][]byte) (*image.RGBA, error) {
	if err := ctx.Err(); err != nil {
		return nil, domain.E(domain.CodeCanceled, "chrome: context done").WithCause(err)
	}
	if err := plan.Validate(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, domain.E(domain.CodeInternal, "chrome renderer is closed")
	}
	if err := c.ensureLocked(ctx, plan, assets); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(plan)
	if err != nil {
		return nil, domain.E(domain.CodeInternal, "encode frame plan: %v", err).WithCause(err)
	}
	expr := "window.renderFrame(" + string(raw) + "); true"
	var ok bool
	if err := c.client.eval(ctx, c.session, expr, &ok); err != nil {
		return nil, domain.E(domain.CodeInternal, "chrome evaluate frame %d: %v", plan.Frame, err).WithCause(err)
	}
	var shot struct {
		Data string `json:"data"`
	}
	if err := c.client.callSession(ctx, c.session, "Page.captureScreenshot", map[string]any{
		"format": "png", "fromSurface": true, "captureBeyondViewport": true,
	}, &shot); err != nil {
		return nil, domain.E(domain.CodeInternal, "chrome screenshot frame %d: %v", plan.Frame, err).WithCause(err)
	}
	decoded, err := base64.StdEncoding.DecodeString(shot.Data)
	if err != nil {
		return nil, domain.E(domain.CodeInternal, "decode chrome screenshot: %v", err).WithCause(err)
	}
	img, err := png.Decode(bytes.NewReader(decoded))
	if err != nil {
		return nil, domain.E(domain.CodeInternal, "decode chrome PNG: %v", err).WithCause(err)
	}
	out := image.NewRGBA(image.Rect(0, 0, plan.Width, plan.Height))
	draw.Draw(out, out.Bounds(), img, img.Bounds().Min, draw.Src)
	return out, nil
}

func (c *Chrome) ensureLocked(ctx context.Context, plan domain.FramePlan, assets map[string][]byte) error {
	if c.client == nil {
		if err := c.launchLocked(ctx); err != nil {
			return err
		}
	}
	key := assetsHash(assets)
	if c.width == plan.Width && c.height == plan.Height && c.assetsKey == key {
		return nil
	}
	html, err := c.buildHTMLLocked(plan.Width, plan.Height, assets)
	if err != nil {
		return err
	}
	if c.htmlPath == "" {
		dir, err := os.MkdirTemp("", "newton-chrome-")
		if err != nil {
			return domain.E(domain.CodeInternal, "create chrome page directory").WithCause(err)
		}
		c.tempDir = dir
		c.htmlPath = filepath.Join(dir, "frame.html")
	}
	if err := os.WriteFile(c.htmlPath, []byte(html), 0o644); err != nil {
		return domain.E(domain.CodeInternal, "write chrome page").WithCause(err)
	}
	if err := c.client.callSession(ctx, c.session, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": plan.Width, "height": plan.Height, "deviceScaleFactor": 1, "mobile": false,
	}, nil); err != nil {
		return err
	}
	url := fileURL(c.htmlPath)
	if err := c.client.callSession(ctx, c.session, "Page.navigate", map[string]any{"url": url}, nil); err != nil {
		return err
	}
	if err := c.waitReadyLocked(ctx); err != nil {
		return err
	}
	c.width, c.height, c.assetsKey = plan.Width, plan.Height, key
	return nil
}

func (c *Chrome) launchLocked(ctx context.Context) error {
	userDir, err := os.MkdirTemp("", "newton-chrome-profile-")
	if err != nil {
		return domain.E(domain.CodeInternal, "create chrome profile").WithCause(err)
	}
	c.userDir = userDir
	args := []string{
		"--headless=new",
		"--remote-debugging-port=0",
		"--remote-allow-origins=*",
		"--user-data-dir=" + userDir,
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-extensions",
		"--hide-scrollbars",
		"--mute-audio",
		"--force-device-scale-factor=1",
		"--force-color-profile=srgb",
		"--disable-lcd-text",
		"--font-render-hinting=none",
		"--disable-gpu",
		"--no-sandbox",
		"--window-size=1920,1080",
		"--disable-features=CalculateNativeWinOcclusion",
		"about:blank",
	}
	cmd := exec.CommandContext(ctx, c.path, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return domain.E(domain.CodeToolMissing, "start chrome: %v", err).WithCause(err)
	}
	c.cmd = cmd
	port, err := waitDevTools(userDir, 30*time.Second)
	if err != nil {
		_ = c.closeLocked()
		return domain.E(domain.CodeInternal, "chrome did not expose DevTools: %v", err).
			WithDetail("%s", tail(stderr.String()))
	}
	ws, err := dialBrowser(port)
	if err != nil {
		_ = c.closeLocked()
		return domain.E(domain.CodeInternal, "connect to chrome DevTools: %v", err).WithCause(err)
	}
	c.ws = ws
	c.client = &cdpClient{ws: ws}
	c.version = browserVersion(port)

	var created struct {
		TargetID string `json:"targetId"`
	}
	if err := c.client.call(ctx, "Target.createTarget", map[string]any{"url": "about:blank"}, &created); err != nil {
		_ = c.closeLocked()
		return err
	}
	var attached struct {
		SessionID string `json:"sessionId"`
	}
	if err := c.client.call(ctx, "Target.attachToTarget", map[string]any{
		"targetId": created.TargetID, "flatten": true,
	}, &attached); err != nil {
		_ = c.closeLocked()
		return err
	}
	c.session = attached.SessionID
	for _, method := range []string{"Page.enable", "Runtime.enable"} {
		if err := c.client.callSession(ctx, c.session, method, map[string]any{}, nil); err != nil {
			_ = c.closeLocked()
			return err
		}
	}
	return nil
}

func (c *Chrome) waitReadyLocked(ctx context.Context) error {
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if err := ctx.Err(); err != nil {
			return domain.E(domain.CodeCanceled, "chrome: context done").WithCause(err)
		}
		var state string
		if err := c.client.eval(ctx, c.session, "document.readyState", &state); err == nil && state == "complete" {
			var fonts bool
			if err := c.client.evalAwait(ctx, c.session,
				`document.fonts.ready.then(() => document.fonts.check("96px NewtonSans"))`, &fonts); err == nil {
				return nil
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	return domain.E(domain.CodeTransient, "chrome page did not become ready")
}

func (c *Chrome) buildHTMLLocked(width, height int, assets map[string][]byte) (string, error) {
	dataURLs := map[string]string{}
	for id, raw := range assets {
		media := "image/png"
		if len(raw) > 3 && raw[0] == 0xff && raw[1] == 0xd8 {
			media = "image/jpeg"
		}
		dataURLs[id] = "data:" + media + ";base64," + base64.StdEncoding.EncodeToString(raw)
	}
	assetJSON, err := json.Marshal(dataURLs)
	if err != nil {
		return "", domain.E(domain.CodeInternal, "encode chrome assets: %v", err).WithCause(err)
	}
	reg := base64.StdEncoding.EncodeToString([]byte(fontBytesRegular))
	bold := base64.StdEncoding.EncodeToString([]byte(fontBytesBold))
	html := strings.NewReplacer(
		"{{W}}", strconv.Itoa(width),
		"{{H}}", strconv.Itoa(height),
		"{{REG}}", reg,
		"{{BOLD}}", bold,
		"{{ASSETS}}", string(assetJSON),
	).Replace(chromeHTML)
	return html, nil
}

func assetsHash(assets map[string][]byte) string {
	h := sha1.New()
	keys := make([]string, 0, len(assets))
	for id := range assets {
		keys = append(keys, id)
	}
	sortStrings(keys)
	for _, id := range keys {
		h.Write([]byte(id))
		h.Write([]byte{0})
		h.Write(assets[id])
	}
	return hex.EncodeToString(h.Sum(nil))
}

func sortStrings(values []string) {
	for i := 1; i < len(values); i++ {
		for j := i; j > 0 && values[j] < values[j-1]; j-- {
			values[j], values[j-1] = values[j-1], values[j]
		}
	}
}

func fileURL(path string) string {
	slashed := filepath.ToSlash(path)
	if runtime.GOOS == "windows" {
		return "file:///" + slashed
	}
	return "file://" + slashed
}

func tail(s string) string {
	if len(s) > 4096 {
		return s[len(s)-4096:]
	}
	return s
}

func waitDevTools(userDir string, timeout time.Duration) (int, error) {
	path := filepath.Join(userDir, "DevToolsActivePort")
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		raw, err := os.ReadFile(path)
		if err == nil && len(raw) > 0 {
			line := strings.SplitN(strings.TrimSpace(string(raw)), "\n", 2)[0]
			if port, err := strconv.Atoi(strings.TrimSpace(line)); err == nil && port > 0 {
				return port, nil
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	return 0, fmt.Errorf("DevToolsActivePort was not written")
}

func dialBrowser(port int) (*websocket.Conn, error) {
	raw, err := httpGet(fmt.Sprintf("http://127.0.0.1:%d/json/version", port))
	if err != nil {
		return nil, err
	}
	var version struct {
		WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
	}
	if err := json.Unmarshal(raw, &version); err != nil {
		return nil, err
	}
	if version.WebSocketDebuggerURL == "" {
		return nil, fmt.Errorf("no webSocketDebuggerUrl")
	}
	return websocket.Dial(version.WebSocketDebuggerURL, "", fmt.Sprintf("http://127.0.0.1:%d", port))
}

func browserVersion(port int) string {
	raw, err := httpGet(fmt.Sprintf("http://127.0.0.1:%d/json/version", port))
	if err != nil {
		return "unknown"
	}
	var version struct {
		Browser string `json:"Browser"`
	}
	_ = json.Unmarshal(raw, &version)
	return strings.TrimSpace(version.Browser)
}

func httpGet(url string) ([]byte, error) {
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(resp.Body); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// cdpClient is a tiny synchronous CDP client. It is enough for one page and one
// caller; events are discarded while waiting for a reply.
type cdpClient struct {
	ws      *websocket.Conn
	muWrite sync.Mutex
	muRead  sync.Mutex
	nextID  int
}

func (c *cdpClient) call(ctx context.Context, method string, params any, out any) error {
	return c.callSession(ctx, "", method, params, out)
}

func (c *cdpClient) callSession(ctx context.Context, session, method string, params any, out any) error {
	c.muWrite.Lock()
	c.nextID++
	id := c.nextID
	msg := map[string]any{"id": id, "method": method, "params": params}
	if session != "" {
		msg["sessionId"] = session
	}
	encoded, err := json.Marshal(msg)
	if err != nil {
		c.muWrite.Unlock()
		return err
	}
	err = websocket.Message.Send(c.ws, string(encoded))
	c.muWrite.Unlock()
	if err != nil {
		return err
	}

	// A CDP reply has no context support. Read in a goroutine and close the
	// socket on deadline so a wedged browser cannot block the caller forever.
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		type received struct {
			raw string
			err error
		}
		ch := make(chan received, 1)
		c.muRead.Lock()
		go func(conn *websocket.Conn) {
			var raw string
			err := websocket.Message.Receive(conn, &raw)
			ch <- received{raw: raw, err: err}
		}(c.ws)
		var message received
		select {
		case message = <-ch:
			c.muRead.Unlock()
		case <-time.After(30 * time.Second):
			c.muRead.Unlock()
			_ = c.ws.Close()
			return fmt.Errorf("%s: chrome did not reply within 30s", method)
		case <-ctx.Done():
			c.muRead.Unlock()
			_ = c.ws.Close()
			return ctx.Err()
		}
		if message.err != nil {
			return message.err
		}
		raw := message.raw
		var reply struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(raw), &reply); err != nil {
			continue
		}
		if reply.ID != id {
			continue
		}
		if reply.Error != nil {
			return fmt.Errorf("%s: %s (%d)", method, reply.Error.Message, reply.Error.Code)
		}
		if out != nil && len(reply.Result) > 0 {
			return json.Unmarshal(reply.Result, out)
		}
		return nil
	}
}

func (c *cdpClient) eval(ctx context.Context, session, expression string, out any) error {
	return c.evalExpr(ctx, session, expression, false, out)
}

func (c *cdpClient) evalAwait(ctx context.Context, session, expression string, out any) error {
	return c.evalExpr(ctx, session, expression, true, out)
}

func (c *cdpClient) evalExpr(ctx context.Context, session, expression string, await bool, out any) error {
	var result struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		Exception *struct {
			Text string `json:"text"`
		} `json:"exceptionDetails"`
	}
	if err := c.callSession(ctx, session, "Runtime.evaluate", map[string]any{
		"expression": expression, "returnByValue": true, "awaitPromise": await,
	}, &result); err != nil {
		return err
	}
	if result.Exception != nil {
		return fmt.Errorf("javascript: %s", result.Exception.Text)
	}
	if out == nil || len(result.Result.Value) == 0 {
		return nil
	}
	return json.Unmarshal(result.Result.Value, out)
}

// Font bytes are injected into the page as data URIs. They are the same Go
// fonts the canvas backend embeds, which keeps the two backends close.
var (
	fontBytesRegular = string(mustFontBytes(false))
	fontBytesBold    = string(mustFontBytes(true))
)

func mustFontBytes(bold bool) []byte {
	if bold {
		return gobold.TTF
	}
	return goregular.TTF
}

const chromeHTML = `<!doctype html>
<html><head><meta charset="utf-8">
<style>
@font-face { font-family:'NewtonSans'; font-weight:400; src:url(data:font/ttf;base64,{{REG}}) format('truetype'); }
@font-face { font-family:'NewtonSans'; font-weight:700; src:url(data:font/ttf;base64,{{BOLD}}) format('truetype'); }
html,body { margin:0; padding:0; background:#000; }
#root { position:relative; width:{{W}}px; height:{{H}}px; overflow:hidden; background:#000; }
.op { position:absolute; box-sizing:border-box; }
</style></head>
<body><div id="root"></div>
<script>
const ASSETS = {{ASSETS}};
function rgba(c){ return 'rgba('+c.r+','+c.g+','+c.b+','+(c.a/255).toFixed(6)+')'; }
function common(el, op){
  el.style.opacity = String(op.opacity);
  var t = '';
  if (op.rotate) t += 'rotate('+op.rotate+'deg) ';
  if (op.scale && op.scale !== 1) t += 'scale('+op.scale+') ';
  if (t) el.style.transform = t;
  el.style.transformOrigin = 'center center';
  if (op.blur) el.style.filter = 'blur('+op.blur+'px)';
  if (op.clip) {
    var top = Math.max(0, op.clip.Y - op.y);
    var left = Math.max(0, op.clip.X - op.x);
    var right = Math.max(0, (op.x + op.w) - (op.clip.X + op.clip.W));
    var bottom = Math.max(0, (op.y + op.h) - (op.clip.Y + op.clip.H));
    el.style.clipPath = 'inset('+top+'px '+right+'px '+bottom+'px '+left+'px)';
  }
}
window.renderFrame = function(plan){
  var root = document.getElementById('root');
  root.style.width = plan.width+'px'; root.style.height = plan.height+'px';
  root.innerHTML = '';
  var ops = plan.ops || [];
  for (var i=0;i<ops.length;i++){
    var op = ops[i];
    if (op.opacity <= 0) continue;
    if (op.kind === 'rect' || op.kind === 'ellipse' || op.kind === 'line') {
      var el = document.createElement('div'); el.className='op';
      el.style.left = op.x+'px'; el.style.top = op.y+'px';
      el.style.width = op.w+'px'; el.style.height = op.h+'px';
      if (op.kind === 'ellipse') el.style.borderRadius = '50%';
      else if (op.kind === 'line') { el.style.height='2px'; el.style.background=rgba(op.fill); }
      else { el.style.background=rgba(op.fill); if (op.radius) el.style.borderRadius=op.radius+'px'; }
      common(el, op); root.appendChild(el);
    } else if (op.kind === 'gradient' && op.gradient) {
      var el = document.createElement('div'); el.className='op';
      el.style.left=op.x+'px'; el.style.top=op.y+'px';
      el.style.width=op.w+'px'; el.style.height=op.h+'px';
      var g = op.gradient;
      var angle = Math.atan2(g.x1-g.x0, -(g.y1-g.y0))*180/Math.PI;
      var stops = g.stops.map(function(s){ return rgba(s.color)+' '+(s.pos*100)+'%'; }).join(',');
      el.style.background='linear-gradient('+angle+'deg,'+stops+')';
      common(el, op); root.appendChild(el);
    } else if (op.kind === 'image' && ASSETS[op.asset_id]) {
      var img = document.createElement('img'); img.className='op';
      img.src = ASSETS[op.asset_id];
      img.style.left=op.x+'px'; img.style.top=op.y+'px';
      img.style.width=op.w+'px'; img.style.height=op.h+'px';
      img.style.objectFit = (op.fit === 'cover' || op.fit === 'fill') ? op.fit : 'contain';
      common(img, op); root.appendChild(img);
    } else if (op.kind === 'text') {
      var t = document.createElement('div'); t.className='op';
      t.style.left=op.x+'px'; t.style.top=op.y+'px';
      t.style.width=op.w+'px'; t.style.height=op.h+'px';
      t.style.fontFamily='NewtonSans'; t.style.fontSize=op.font_size+'px';
      t.style.fontWeight=op.bold?'700':'400';
      t.style.lineHeight='1.05'; t.style.whiteSpace='pre-wrap';
      t.style.color=rgba(op.fill); t.style.textAlign=op.align||'left';
      if (op.tracking) t.style.letterSpacing=op.tracking+'px';
      t.textContent=op.text;
      common(t, op); root.appendChild(t);
    }
  }
};
</script></body></html>`

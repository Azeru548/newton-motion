// Command chrome renders the shared scene in headless Chrome.
//
// Chrome is driven over the DevTools Protocol directly (one WebSocket, no
// chromedp dependency) so that startup cost, per-frame evaluate cost and
// screenshot cost can be measured separately, and so the dependency surface of
// the Chrome option is measured honestly rather than through a convenience
// library.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"image"
	"image/png"
	"io"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"text/template"
	"time"

	"golang.org/x/net/websocket"

	"newton.local/spike/rendering/scene"
)

const chromePath = `C:\Program Files (x86)\Google\Chrome\Application\chrome.exe`

func main() {
	out := flag.String("out", "out/chrome", "output directory")
	frames := flag.Int("frames", scene.Frames, "number of frames")
	flag.Parse()

	if err := os.MkdirAll(*out, 0o755); err != nil {
		panic(err)
	}

	reg, bold := scene.Fonts()
	html := buildHTML(*out, reg, bold)

	startAll := time.Now()

	userDir, err := os.MkdirTemp("", "newton-spike-chrome-")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(userDir)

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
		"--window-size=1920,1080",
		"--disable-features=CalculateNativeWinOcclusion",
		"about:blank",
	}
	cmd := exec.Command(chromePath, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		panic(fmt.Errorf("start chrome: %w", err))
	}
	defer func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	}()

	port, err := waitForDevTools(userDir, 30*time.Second)
	if err != nil {
		panic(fmt.Errorf("%w\nstderr: %s", err, stderr.String()))
	}
	startup := time.Since(startAll)

	ws, err := dialBrowser(port)
	if err != nil {
		panic(fmt.Errorf("dial devtools: %w\nstderr: %s", err, stderr.String()))
	}
	defer ws.Close()

	c := newCDP(ws)
	var created struct {
		TargetID string `json:"targetId"`
	}
	if err := c.call("Target.createTarget", map[string]any{"url": "about:blank"}, &created); err != nil {
		panic(err)
	}
	var attached struct {
		SessionID string `json:"sessionId"`
	}
	if err := c.call("Target.attachToTarget", map[string]any{"targetId": created.TargetID, "flatten": true}, &attached); err != nil {
		panic(err)
	}
	sess := attached.SessionID

	for _, m := range []string{"Page.enable", "Runtime.enable"} {
		if err := c.callSession(sess, m, map[string]any{}, nil); err != nil {
			panic(err)
		}
	}
	if err := c.callSession(sess, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": scene.Width, "height": scene.Height, "deviceScaleFactor": 1, "mobile": false,
	}, nil); err != nil {
		panic(err)
	}

	fileURL := "file:///" + strings.TrimPrefix(filepath.ToSlash(html), "/")
	if err := c.callSession(sess, "Page.navigate", map[string]any{"url": fileURL}, nil); err != nil {
		panic(err)
	}
	if err := waitReady(c, sess, 30*time.Second); err != nil {
		panic(err)
	}

	type frameResult struct {
		Frame    int     `json:"frame"`
		EvalMs   float64 `json:"eval_ms"`
		ShotMs   float64 `json:"shot_ms"`
		DecodeMs float64 `json:"decode_ms"`
		Hash     string  `json:"hash"`
		Bytes    int     `json:"png_bytes"`
	}
	results := make([]frameResult, 0, *frames)
	var evalTotal, shotTotal time.Duration

	renderStart := time.Now()
	for f := 0; f < *frames; f++ {
		ops, err := json.Marshal(scene.Frame(float64(f) / float64(scene.FPS)))
		if err != nil {
			panic(err)
		}
		expr := fmt.Sprintf("window.renderFrame(%s); true", ops)

		t0 := time.Now()
		var ok bool
		if err := evalValue(c, sess, expr, ok2Ptr(&ok)); err != nil {
			panic(fmt.Errorf("eval frame %d: %w", f, err))
		}
		evalMs := time.Since(t0)

		t1 := time.Now()
		var shot struct {
			Data string `json:"data"`
		}
		if err := c.callSession(sess, "Page.captureScreenshot", map[string]any{
			"format": "png", "fromSurface": true, "captureBeyondViewport": true,
		}, &shot); err != nil {
			panic(fmt.Errorf("screenshot frame %d: %w", f, err))
		}
		shotMs := time.Since(t1)

		t2 := time.Now()
		raw, err := base64.StdEncoding.DecodeString(shot.Data)
		if err != nil {
			panic(err)
		}
		img, err := png.Decode(bytes.NewReader(raw))
		if err != nil {
			panic(err)
		}
		decodeMs := time.Since(t2)

		if err := os.WriteFile(filepath.Join(*out, fmt.Sprintf("frame_%03d.png", f)), raw, 0o644); err != nil {
			panic(err)
		}

		evalTotal += evalMs
		shotTotal += shotMs
		results = append(results, frameResult{
			Frame: f, EvalMs: ms(evalMs), ShotMs: ms(shotMs), DecodeMs: ms(decodeMs),
			Hash: hashImage(img), Bytes: len(raw),
		})
	}
	renderWall := time.Since(renderStart)

	// Determinism: the same frame twice, with identical input.
	detA := capture(c, sess, 45)
	detB := capture(c, sess, 45)

	var all, shots []float64
	for _, r := range results {
		all = append(all, r.EvalMs+r.ShotMs+r.DecodeMs)
		shots = append(shots, r.ShotMs)
	}
	sort.Float64s(all)
	sort.Float64s(shots)

	jsHeap := metrics(c, sess)

	summary := map[string]any{
		"backend":             "headless chrome",
		"chrome_version":      chromeVersion(port),
		"frames":              *frames,
		"width":               scene.Width,
		"height":              scene.Height,
		"fps":                 scene.FPS,
		"startup_ms":          ms(startup),
		"render_wall_ms":      ms(renderWall),
		"mean_frame_ms":       mean(all),
		"p50_frame_ms":        pct(all, 0.50),
		"p95_frame_ms":        pct(all, 0.95),
		"max_frame_ms":        all[len(all)-1],
		"mean_eval_ms":        ms(evalTotal) / float64(*frames),
		"mean_screenshot_ms":  ms(shotTotal) / float64(*frames),
		"p50_screenshot_ms":   pct(shots, 0.50),
		"p95_screenshot_ms":   pct(shots, 0.95),
		"determinism_same":    detA == detB,
		"frame45_hash":        detA,
		"js_heap_bytes":       jsHeap,
		"browser_working_set": workingSetOfPID(uint32(cmd.Process.Pid)),
		"browser_pid":         cmd.Process.Pid,
		"frames_detail":       results,
	}
	b, _ := json.MarshalIndent(summary, "", "  ")
	if err := os.WriteFile(filepath.Join(*out, "metrics.json"), b, 0o644); err != nil {
		panic(err)
	}

	fmt.Printf("backend=chrome version=%s frames=%d startup=%.0fms wall=%.0fms mean=%.2fms p50=%.2fms p95=%.2fms shot_mean=%.2fms deterministic=%v\n",
		chromeVersion(port), *frames, ms(startup), ms(renderWall), mean(all), pct(all, .5), pct(all, .95), ms(shotTotal)/float64(*frames), detA == detB)
	fmt.Printf("js_heap=%.1fMB browser_working_set=%.1fMB\n", jsHeap/1e6, float64(workingSetOfPID(uint32(cmd.Process.Pid)))/1e6)
}

func capture(c *cdp, sess string, frame int) string {
	ops, _ := json.Marshal(scene.Frame(float64(frame) / float64(scene.FPS)))
	_ = evalValue(c, sess, fmt.Sprintf("window.renderFrame(%s); true", ops), nil)
	var shot struct {
		Data string `json:"data"`
	}
	if err := c.callSession(sess, "Page.captureScreenshot", map[string]any{
		"format": "png", "fromSurface": true, "captureBeyondViewport": true,
	}, &shot); err != nil {
		return ""
	}
	raw, _ := base64.StdEncoding.DecodeString(shot.Data)
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return ""
	}
	return hashImage(img)
}

func waitReady(c *cdp, sess string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var last string
	for time.Now().Before(deadline) {
		var state string
		if err := evalValue(c, sess, `document.readyState`, &state); err == nil && state == "complete" {
			var fonts bool
			err := evalValueAwait(c, sess, `document.fonts.ready.then(() => document.fonts.check("96px GoSans"))`, &fonts)
			if err == nil {
				_ = evalValueAwait(c, sess, `new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)))`, nil)
				return nil
			}
			last = "fonts: " + err.Error()
		} else if err != nil {
			last = err.Error()
		} else {
			last = "readyState=" + state
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("page did not become ready within %s (last: %s)", timeout, last)
}

// evalValue runs an expression and decodes its by-value result.
func evalValue(c *cdp, sess, expr string, out any) error {
	return eval(c, sess, expr, false, out)
}

func evalValueAwait(c *cdp, sess, expr string, out any) error {
	return eval(c, sess, expr, true, out)
}

func eval(c *cdp, sess, expr string, await bool, out any) error {
	var res struct {
		Result struct {
			Value       json.RawMessage `json:"value"`
			Description string          `json:"description"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text string `json:"text"`
		} `json:"exceptionDetails"`
	}
	if err := c.callSession(sess, "Runtime.evaluate", map[string]any{
		"expression": expr, "returnByValue": true, "awaitPromise": await,
	}, &res); err != nil {
		return err
	}
	if res.ExceptionDetails != nil {
		return fmt.Errorf("js exception: %s", res.ExceptionDetails.Text)
	}
	if out == nil || len(res.Result.Value) == 0 {
		return nil
	}
	return json.Unmarshal(res.Result.Value, out)
}

func ok2Ptr(b *bool) *bool { return b }

func metrics(c *cdp, sess string) float64 {
	if err := c.callSession(sess, "Performance.enable", map[string]any{}, nil); err != nil {
		return 0
	}
	var res struct {
		Metrics []struct {
			Name  string  `json:"name"`
			Value float64 `json:"value"`
		} `json:"metrics"`
	}
	if err := c.callSession(sess, "Performance.getMetrics", map[string]any{}, &res); err != nil {
		return 0
	}
	for _, m := range res.Metrics {
		if m.Name == "JSHeapUsedSize" {
			return m.Value
		}
	}
	return 0
}

func chromeVersion(port int) string {
	b, err := httpGet(fmt.Sprintf("http://127.0.0.1:%d/json/version", port))
	if err != nil {
		return "unknown"
	}
	var v struct {
		Browser string `json:"Browser"`
	}
	_ = json.Unmarshal(b, &v)
	return strings.TrimSpace(v.Browser)
}

func httpGet(u string) ([]byte, error) {
	resp, err := http.Get(u)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(resp.Body)
}

func waitForDevTools(userDir string, timeout time.Duration) (int, error) {
	path := filepath.Join(userDir, "DevToolsActivePort")
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		b, err := os.ReadFile(path)
		if err == nil && len(b) > 0 {
			lines := strings.SplitN(strings.TrimSpace(string(b)), "\n", 2)
			var port int
			if _, err := fmt.Sscanf(strings.TrimSpace(lines[0]), "%d", &port); err == nil && port > 0 {
				return port, nil
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return 0, fmt.Errorf("DevToolsActivePort not written")
}

func dialBrowser(port int) (*websocket.Conn, error) {
	b, err := httpGet(fmt.Sprintf("http://127.0.0.1:%d/json/version", port))
	if err != nil {
		return nil, err
	}
	var v struct {
		WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return nil, err
	}
	if v.WebSocketDebuggerURL == "" {
		return nil, fmt.Errorf("no webSocketDebuggerUrl in /json/version")
	}
	return websocket.Dial(v.WebSocketDebuggerURL, "", fmt.Sprintf("http://127.0.0.1:%d", port))
}

// ---- minimal CDP client ----

type cdp struct {
	ws      *websocket.Conn
	muWrite sync.Mutex
	muRead  sync.Mutex
	nextID  int
}

func newCDP(ws *websocket.Conn) *cdp { return &cdp{ws: ws} }

func (c *cdp) call(method string, params any, out any) error {
	return c.callSession("", method, params, out)
}

func (c *cdp) callSession(session, method string, params any, out any) error {
	c.muWrite.Lock()
	c.nextID++
	id := c.nextID
	msg := map[string]any{"id": id, "method": method, "params": params}
	if session != "" {
		msg["sessionId"] = session
	}
	b, err := json.Marshal(msg)
	if err != nil {
		c.muWrite.Unlock()
		return err
	}
	if err := websocket.Message.Send(c.ws, string(b)); err != nil {
		c.muWrite.Unlock()
		return err
	}
	c.muWrite.Unlock()

	deadline := time.Now().Add(25 * time.Second)
	for {
		c.muRead.Lock()
		_ = c.ws.SetReadDeadline(deadline)
		var raw string
		err := websocket.Message.Receive(c.ws, &raw)
		if err != nil {
			c.muRead.Unlock()
			return err
		}
		var resp struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(raw), &resp); err != nil {
			c.muRead.Unlock()
			continue
		}
		c.muRead.Unlock()

		if resp.ID != id {
			continue // event, or a reply to a previous call
		}
		if resp.Error != nil {
			return fmt.Errorf("%s: %s (code %d)", method, resp.Error.Message, resp.Error.Code)
		}
		if out != nil && len(resp.Result) > 0 {
			return json.Unmarshal(resp.Result, out)
		}
		return nil
	}
}

// ---- HTML ----

func buildHTML(outDir string, reg, bold []byte) string {
	const page = `<!doctype html>
<html><head><meta charset="utf-8">
<style>
  @font-face { font-family:'GoSans'; font-weight:400;
    src:url(data:font/ttf;base64,{{.Reg}}) format('truetype'); }
  @font-face { font-family:'GoSans'; font-weight:700;
    src:url(data:font/ttf;base64,{{.Bold}}) format('truetype'); }
  html,body { margin:0; padding:0; background:#000; }
  #root { position:relative; width:{{.W}}px; height:{{.H}}px; overflow:hidden; }
  .op { position:absolute; box-sizing:border-box; }
</style></head>
<body><div id="root"></div>
<script>
function rgba(c){ return 'rgba('+c.R+','+c.G+','+c.B+','+(c.A/255).toFixed(6)+')'; }
function applyCommon(el, op){
  el.style.opacity = String(op.Opacity);
  var t = '';
  if (op.Rotate) t += 'rotate('+op.Rotate+'deg) ';
  if (op.Scale && op.Scale !== 1) t += 'scale('+op.Scale+')';
  if (t) el.style.transform = t;
  el.style.transformOrigin = 'center center';
}
window.renderFrame = function(ops){
  var root = document.getElementById('root');
  root.innerHTML = '';
  for (var i=0;i<ops.length;i++){
    var op = ops[i];
    if (op.Kind === 'rect' || op.Kind === 'circle'){
      var el = document.createElement('div');
      el.className = 'op';
      el.style.left = op.X+'px'; el.style.top = op.Y+'px';
      el.style.width = op.W+'px'; el.style.height = op.H+'px';
      el.style.background = rgba(op.Fill);
      if (op.Kind === 'circle') el.style.borderRadius = '50%';
      else if (op.Radius) el.style.borderRadius = op.Radius+'px';
      if (op.Stroke) el.style.border = op.Stroke.Width+'px solid '+rgba(op.Stroke.Color);
      applyCommon(el, op);
      root.appendChild(el);
    } else if (op.Kind === 'gradient'){
      var el = document.createElement('div');
      el.className = 'op';
      el.style.left = op.X+'px'; el.style.top = op.Y+'px';
      el.style.width = op.W+'px'; el.style.height = op.H+'px';
      var g = op.Grad;
      var ang = Math.atan2(g.X1-g.X0, -(g.Y1-g.Y0)) * 180 / Math.PI;
      var stops = g.Stops.map(function(s){ return rgba(s.Color)+' '+(s.Pos*100)+'%'; }).join(',');
      el.style.background = 'linear-gradient('+ang+'deg,'+stops+')';
      if (op.MaskR) el.style.clipPath = 'circle(50% at 50% 50%)';
      applyCommon(el, op);
      root.appendChild(el);
    } else if (op.Kind === 'path'){
      var ns='http://www.w3.org/2000/svg';
      var svg=document.createElementNS(ns,'svg');
      svg.setAttribute('width','10'); svg.setAttribute('height','10');
      svg.style.overflow='visible';
      svg.style.position='absolute';
      svg.style.left=op.X+'px'; svg.style.top=op.Y+'px';
      var p=document.createElementNS(ns,'path');
      p.setAttribute('d', op.PathD);
      p.setAttribute('fill', rgba(op.Fill));
      if (op.Stroke){
        p.setAttribute('stroke', rgba(op.Stroke.Color));
        p.setAttribute('stroke-width', String(op.Stroke.Width));
        p.setAttribute('stroke-linejoin','miter');
      }
      svg.appendChild(p); root.appendChild(svg);
    } else if (op.Kind === 'text'){
      var t=document.createElement('div');
      t.style.position='absolute';
      t.style.left=op.X+'px';
      t.style.top=(op.Y - {{.AscentRatio}}*op.FontSize)+'px';
      t.style.fontFamily='GoSans';
      t.style.fontSize=op.FontSize+'px';
      t.style.fontWeight=op.Bold?'700':'400';
      t.style.lineHeight='1';
      t.style.whiteSpace='pre';
      t.style.color=rgba(op.Fill);
      t.style.opacity=String(op.Opacity);
      if (op.Tracking) t.style.letterSpacing=op.Tracking+'px';
      t.textContent=op.Text;
      root.appendChild(t);
    }
  }
};
</script></body></html>`

	t := template.Must(template.New("page").Parse(page))
	var b strings.Builder
	_ = t.Execute(&b, map[string]any{
		"Reg":          base64.StdEncoding.EncodeToString(reg),
		"Bold":         base64.StdEncoding.EncodeToString(bold),
		"W":            scene.Width,
		"H":            scene.Height,
		"AscentRatio":  0.928,
	})
	path := filepath.Join(outDir, "scene.html")
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		panic(err)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		panic(err)
	}
	return filepath.ToSlash(abs)
}

func hashImage(img image.Image) string {
	b := img.Bounds()
	h := sha256.New()
	var px [4]byte
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, bl, a := img.At(x, y).RGBA()
			px = [4]byte{byte(r >> 8), byte(g >> 8), byte(bl >> 8), byte(a >> 8)}
			h.Write(px[:])
		}
	}
	return fmt.Sprintf("%x", h.Sum(nil))[:16]
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

func mean(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	var s float64
	for _, x := range v {
		s += x
	}
	return s / float64(len(v))
}

func pct(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	i := int(math.Ceil(p*float64(len(sorted)))) - 1
	if i < 0 {
		i = 0
	}
	if i >= len(sorted) {
		i = len(sorted) - 1
	}
	return sorted[i]
}

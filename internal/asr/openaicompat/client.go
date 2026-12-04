// Package openaicompat is Newton's ASR adapter for the OpenAI-compatible
// `/audio/transcriptions` endpoint (NEWTON_PHASE_1, §7.2 stage 10). Any server
// that accepts multipart audio and returns verbose JSON works: OpenAI,
// a local whisper.cpp server, or a hosted gateway.
//
// The adapter never logs the key, never builds a URL from user input beyond the
// configured base, and treats an unconfigured endpoint as a configuration error
// so the speech stage degrades a reference instead of failing ingestion.
package openaicompat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"newton/internal/domain"
	"newton/internal/ports"
)

// DefaultTimeout bounds one transcription. A 3-minute reference at 16 kHz mono
// transcribes in a few seconds; a request that takes minutes is stuck.
const DefaultTimeout = 120 * time.Second

// maxResponseBytes caps the response body. A transcript for a 10-minute clip is
// a few hundred kilobytes; anything larger is a broken server.
const maxResponseBytes = 32 << 20

// Options configures the client. The struct is assembled by app from
// configuration, never from a command-line secret.
type Options struct {
	// BaseURL is the API root including the version, e.g.
	// https://api.openai.com/v1. The path /audio/transcriptions is appended.
	BaseURL string
	Model   string
	APIKey  string
	// Language is the default ISO-639-1 hint; a per-request option wins.
	Language string
	Timeout  time.Duration
	// HTTPClient is injectable for tests. It must not be shared with a
	// different timeout policy.
	HTTPClient *http.Client
}

// Client is a ports.Transcriber.
type Client struct {
	endpoint string
	model    string
	apiKey   string
	language string
	timeout  time.Duration
	http     *http.Client
}

var _ ports.Transcriber = (*Client)(nil)

// New validates the options and returns the client. A missing base URL or model
// is CodeConfig: it is the user's configuration to fix, not a transient fault.
func New(opts Options) (*Client, error) {
	base := strings.TrimSpace(opts.BaseURL)
	if base == "" {
		return nil, domain.E(domain.CodeConfig, "no ASR endpoint is configured").
			WithHint("set [asr] base_url and model in config.toml, or run with --no-speech").
			WithDetail("the speech stage is optional; ingestion continues without it")
	}
	parsed, err := url.Parse(base)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return nil, domain.E(domain.CodeConfig, "asr.base_url %q is not an http(s) URL", base)
	}
	model := strings.TrimSpace(opts.Model)
	if model == "" {
		return nil, domain.E(domain.CodeConfig, "asr.model is empty").
			WithHint("set [asr] model, e.g. \"whisper-1\"")
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	httpClient := opts.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: timeout}
	}
	return &Client{
		endpoint: strings.TrimRight(base, "/") + "/audio/transcriptions",
		model:    model,
		apiKey:   opts.APIKey,
		language: opts.Language,
		timeout:  timeout,
		http:     httpClient,
	}, nil
}

// Identity names the model for the observation's extractor version.
func (c *Client) Identity() string { return "asr:openaicompat:" + c.model }

// Transcribe uploads audio and maps the verbose JSON response to a transcript.
// Cue times are converted to milliseconds and validated: out-of-order cues are
// rejected rather than stored as a transcript that rewinds.
func (c *Client) Transcribe(ctx context.Context, audio io.Reader, filename string, opt ports.TranscribeOptions) (domain.Transcript, error) {
	if audio == nil {
		return domain.Transcript{}, domain.E(domain.CodeInternal, "transcribe: nil audio reader")
	}
	timeout := c.timeout
	if opt.Timeout > 0 {
		timeout = opt.Timeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	name := filename
	if strings.TrimSpace(name) == "" {
		name = "audio.wav"
	}
	part, err := writer.CreateFormFile("file", path.Base(name))
	if err != nil {
		return domain.Transcript{}, domain.E(domain.CodeInternal, "build ASR request").WithCause(err)
	}
	// Stream into the multipart body under the context so cancellation stops
	// the read, not just the HTTP call.
	if _, err := io.Copy(part, &ctxReader{ctx: ctx, r: audio}); err != nil {
		return domain.Transcript{}, domain.E(domain.CodeCanceled, "read audio for transcription").WithCause(err)
	}
	_ = writer.WriteField("model", c.model)
	_ = writer.WriteField("response_format", "verbose_json")
	_ = writer.WriteField("timestamp_granularities[]", "segment")
	language := opt.Language
	if language == "" {
		language = c.language
	}
	if language != "" {
		_ = writer.WriteField("language", language)
	}
	if prompt := strings.TrimSpace(opt.Prompt); prompt != "" {
		_ = writer.WriteField("prompt", prompt)
	}
	if err := writer.Close(); err != nil {
		return domain.Transcript{}, domain.E(domain.CodeInternal, "finish ASR request").WithCause(err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, &body)
	if err != nil {
		return domain.Transcript{}, domain.E(domain.CodeInternal, "build ASR request").WithCause(err)
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	req.Header.Set("User-Agent", "newton")

	resp, err := c.http.Do(req)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return domain.Transcript{}, domain.E(domain.CodeTransient, "ASR request timed out after %s", timeout)
		}
		if errors.Is(ctx.Err(), context.Canceled) {
			return domain.Transcript{}, domain.E(domain.CodeCanceled, "ASR request canceled").WithCause(ctx.Err())
		}
		// The URL is safe to name; the key and the body are not.
		return domain.Transcript{}, domain.E(domain.CodeTransient, "ASR request to %s failed", c.redactedEndpoint()).
			WithCause(err)
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return domain.Transcript{}, domain.E(domain.CodeTransient, "read ASR response").WithCause(err)
	}
	if resp.StatusCode != http.StatusOK {
		return domain.Transcript{}, c.statusError(resp.StatusCode, raw)
	}

	var parsed transcriptResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return domain.Transcript{}, domain.E(domain.CodeInternal, "ASR returned invalid JSON").
			WithDetail("%v", err).
			WithCause(err)
	}
	transcript := domain.Transcript{
		Text:     strings.TrimSpace(parsed.Text),
		Language: parsed.Language,
		Model:    c.model,
	}
	for _, cue := range parsed.Segments {
		text := strings.TrimSpace(cue.Text)
		if text == "" {
			continue
		}
		transcript.Segments = append(transcript.Segments, domain.TranscriptSegment{
			Start: domain.Millis(secondsToMS(cue.Start)),
			End:   domain.Millis(secondsToMS(cue.End)),
			Text:  text,
		})
	}
	if transcript.Language == "" {
		transcript.Language = language
	}
	if err := transcript.Validate(); err != nil {
		return domain.Transcript{}, domain.E(domain.CodeInternal, "ASR returned an unusable transcript").
			WithDetail("%s", firstMessage(err)).
			WithCause(err)
	}
	return transcript, nil
}

type transcriptResponse struct {
	Text     string `json:"text"`
	Language string `json:"language"`
	Segments []struct {
		Start float64 `json:"start"`
		End   float64 `json:"end"`
		Text  string  `json:"text"`
	} `json:"segments"`
}

// statusError maps an HTTP failure to a domain code. Auth is a configuration
// problem, throttling and 5xx are retryable, and a 4xx is the request's fault.
func (c *Client) statusError(status int, body []byte) error {
	detail := providerMessage(body)
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return domain.E(domain.CodeConfig, "the ASR endpoint rejected the credentials (HTTP %d)", status).
			WithDetail("%s", detail).
			WithHint("check the environment variable named by [asr] api_key_env")
	case status == http.StatusTooManyRequests:
		return domain.E(domain.CodeRateLimited, "the ASR endpoint is throttling requests (HTTP 429)").
			WithDetail("%s", detail).
			WithHint("retry later, or use a smaller reference")
	case status >= 500:
		return domain.E(domain.CodeTransient, "the ASR endpoint failed (HTTP %d)", status).
			WithDetail("%s", detail)
	case status == http.StatusNotFound:
		return domain.E(domain.CodeCapability, "the ASR endpoint has no /audio/transcriptions route (HTTP 404)").
			WithDetail("%s", detail).
			WithHint("check that [asr] base_url includes the API version, e.g. https://api.openai.com/v1")
	}
	return domain.E(domain.CodeValidation, "the ASR endpoint rejected the request (HTTP %d)", status).
		WithDetail("%s", detail)
}

// providerMessage extracts a short, model-provided error message. It is capped
// because a provider can echo the request back.
func providerMessage(body []byte) string {
	var parsed struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &parsed); err == nil && parsed.Error.Message != "" {
		return truncate(parsed.Error.Message, 300)
	}
	return truncate(strings.TrimSpace(string(body)), 300)
}

func truncate(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n]) + "…"
}

// redactedEndpoint names the host and path without any user info.
func (c *Client) redactedEndpoint() string {
	parsed, err := url.Parse(c.endpoint)
	if err != nil {
		return "the ASR endpoint"
	}
	parsed.User = nil
	return parsed.String()
}

func secondsToMS(seconds float64) int64 {
	if seconds < 0 {
		return 0
	}
	return int64(seconds*1000 + 0.5)
}

// firstMessage renders a typed error's message without its code prefix.
func firstMessage(err error) string {
	var typed *domain.Error
	if errors.As(err, &typed) && typed.Message != "" {
		return typed.Message
	}
	if err == nil {
		return ""
	}
	return err.Error()
}

// String renders the client for logs without the key.
func (c *Client) String() string {
	return fmt.Sprintf("openai-compat(%s, model=%s)", c.redactedEndpoint(), c.model)
}

// ctxReader turns cancellation into a read error.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c *ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

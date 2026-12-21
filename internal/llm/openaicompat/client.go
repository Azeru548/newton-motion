// Package openaicompat is Newton's optional interpretation adapter for an
// OpenAI-compatible /chat/completions endpoint. It is only called by an
// explicit `knowledge extract --interpret`; deterministic extraction and every
// other command work with no endpoint configured.
//
// The adapter receives measured scenes and, when supplied, their keyframes. It
// returns claims that the application validates and stores with basis
// "inferred". A model response can never become an observed pattern, and it
// cannot name a segment the caller did not provide.
package openaicompat

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"newton/internal/domain"
	"newton/internal/ports"
)

// DefaultTimeout bounds one interpretation request.
const DefaultTimeout = 120 * time.Second

const maxResponseBytes = 8 << 20
const maxInferredPatterns = 64
const maxImages = 8

// Options configures the client. Secrets arrive as values assembled by app from
// an environment variable named in configuration, never from a flag.
type Options struct {
	Provider   string
	BaseURL    string
	Model      string
	APIKey     string
	Timeout    time.Duration
	Headers    map[string]string
	HTTPClient *http.Client
}

// Client implements the generic LLM port and the two Phase 3–5 domain ports.
type Client struct {
	endpoint string
	provider string
	model    string
	apiKey   string
	headers  map[string]string
	http     *http.Client
}

var _ ports.LLM = (*Client)(nil)
var _ ports.MotionInterpreter = (*Client)(nil)

// New validates the endpoint. Missing configuration is CodeConfig, because it
// is the user's explicit request that cannot be served, not a transient fault.
func New(opts Options) (*Client, error) {
	base := strings.TrimSpace(opts.BaseURL)
	if base == "" {
		return nil, domain.E(domain.CodeConfig, "no interpretation endpoint is configured").
			WithHint("set [llm] base_url and model in config.toml, or run extraction without --interpret")
	}
	parsed, err := url.Parse(base)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return nil, domain.E(domain.CodeConfig, "llm.base_url %q is not an http(s) URL", base)
	}
	model := strings.TrimSpace(opts.Model)
	if model == "" {
		return nil, domain.E(domain.CodeConfig, "llm.model is empty").
			WithHint("set [llm] model in config.toml")
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	httpClient := opts.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: timeout}
	}
	provider := strings.TrimSpace(opts.Provider)
	if provider == "" {
		provider = "openai-compatible"
	}
	headers := make(map[string]string, len(opts.Headers))
	for key, value := range opts.Headers {
		headers[key] = value
	}
	return &Client{
		endpoint: strings.TrimRight(base, "/") + "/chat/completions",
		provider: provider, model: model, apiKey: strings.TrimSpace(opts.APIKey),
		headers: headers, http: httpClient,
	}, nil
}

// Identity names the provider instance and model for provenance.
func (c *Client) Identity() ports.LLMIdentity {
	return ports.LLMIdentity{Provider: c.provider, Model: c.model}
}

// Capabilities advertises only what this adapter implements. JSON schema and
// streaming are deliberately false; a caller that needs them fails before a
// request instead of receiving a silently weaker format.
func (c *Client) Capabilities() ports.LLMCapabilities {
	return ports.LLMCapabilities{
		StructuredOutput: true,
		Vision:           true,
	}
}

func (c *Client) applyHeaders(req *http.Request) {
	req.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	for key, value := range c.headers {
		req.Header.Set(key, value)
	}
}

type chatRequest struct {
	Model          string            `json:"model"`
	Messages       []chatMessage     `json:"messages"`
	Temperature    float64           `json:"temperature"`
	MaxTokens      int               `json:"max_tokens,omitempty"`
	ResponseFormat *chatResponseType `json:"response_format,omitempty"`
}

type chatResponseType struct {
	Type string `json:"type"`
}

type chatMessage struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

type textPart struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type imagePart struct {
	Type     string `json:"type"`
	ImageURL struct {
		URL string `json:"url"`
	} `json:"image_url"`
}

type chatResponse struct {
	Model   string `json:"model"`
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
	Usage struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
		TotalTokens      int `json:"total_tokens"`
	} `json:"usage"`
}

type inferenceBody struct {
	Patterns []struct {
		SegmentID  string   `json:"segment_id"`
		Kind       string   `json:"kind"`
		Behavior   string   `json:"behavior"`
		StartMS    *float64 `json:"start_ms"`
		EndMS      *float64 `json:"end_ms"`
		Confidence float64  `json:"confidence"`
		Rationale  string   `json:"rationale"`
	} `json:"patterns"`
	Summary string `json:"summary"`
}

// Interpret calls the endpoint and validates its JSON before returning.
func (c *Client) Interpret(ctx context.Context, input domain.MotionInferenceInput) (domain.MotionInference, error) {
	if err := ctx.Err(); err != nil {
		return domain.MotionInference{}, domain.E(domain.CodeCanceled, "interpretation canceled").WithCause(err)
	}
	if len(input.Scenes) == 0 {
		return domain.MotionInference{}, domain.E(domain.CodeValidation, "interpretation needs at least one scene")
	}
	contextJSON, err := json.Marshal(struct {
		ReferenceID string                  `json:"reference_id"`
		Scenes      []domain.InferenceScene `json:"scenes"`
		Patterns    []domain.MotionPattern  `json:"patterns"`
	}{input.ReferenceID.String(), input.Scenes, input.Patterns})
	if err != nil {
		return domain.MotionInference{}, domain.E(domain.CodeInternal, "encode interpretation input: %v", err).WithCause(err)
	}

	parts := []any{textPart{Type: "text", Text: string(contextJSON)}}
	images := 0
	for _, scene := range input.Scenes {
		for _, image := range scene.Images {
			if images >= maxImages {
				break
			}
			media := image.MediaType
			if media == "" {
				media = "image/jpeg"
			}
			var part imagePart
			part.Type = "image_url"
			part.ImageURL.URL = "data:" + media + ";base64," + base64.StdEncoding.EncodeToString(image.Data)
			parts = append(parts, part)
			images++
		}
	}
	req := chatRequest{
		Model: c.model,
		Messages: []chatMessage{
			{Role: "system", Content: systemPrompt},
			{Role: "user", Content: parts},
		},
		Temperature: 0.2,
	}
	req.ResponseFormat = &chatResponseType{Type: "json_object"}
	body, err := json.Marshal(req)
	if err != nil {
		return domain.MotionInference{}, domain.E(domain.CodeInternal, "encode interpretation request: %v", err).WithCause(err)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return domain.MotionInference{}, domain.E(domain.CodeInternal, "build interpretation request: %v", err).WithCause(err)
	}
	c.applyHeaders(httpReq)
	resp, err := c.http.Do(httpReq)
	if err != nil {
		return domain.MotionInference{}, domain.E(domain.CodeTransient, "interpretation request failed").WithCause(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return domain.MotionInference{}, domain.E(domain.CodeTransient, "read interpretation response").WithCause(err)
	}
	if len(raw) > maxResponseBytes {
		return domain.MotionInference{}, domain.E(domain.CodeCapability,
			"interpretation response exceeds %d bytes", maxResponseBytes)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return domain.MotionInference{}, statusError(resp.StatusCode, raw)
	}
	var parsed chatResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return domain.MotionInference{}, domain.E(domain.CodeCapability,
			"interpretation endpoint returned invalid JSON: %v", err).WithCause(err)
	}
	if len(parsed.Choices) == 0 {
		return domain.MotionInference{}, domain.E(domain.CodeCapability,
			"interpretation response has no choices")
	}
	content := stripFence(parsed.Choices[0].Message.Content)
	var claims inferenceBody
	if err := json.Unmarshal([]byte(content), &claims); err != nil {
		return domain.MotionInference{}, domain.E(domain.CodeCapability,
			"interpretation was not the requested JSON object: %v", err).WithCause(err)
	}
	if len(claims.Patterns) > maxInferredPatterns {
		return domain.MotionInference{}, domain.E(domain.CodeCapability,
			"interpretation returned %d patterns, limit is %d", len(claims.Patterns), maxInferredPatterns)
	}

	bySegment := make(map[string]domain.InferenceScene, len(input.Scenes))
	for _, scene := range input.Scenes {
		bySegment[scene.SegmentID] = scene
	}
	out := domain.MotionInference{Model: parsed.Model, Summary: strings.TrimSpace(claims.Summary)}
	if out.Model == "" {
		out.Model = c.model
	}
	for i, claim := range claims.Patterns {
		scene, ok := bySegment[claim.SegmentID]
		if !ok {
			return domain.MotionInference{}, domain.E(domain.CodeCapability,
				"interpretation pattern %d cites unknown segment %q", i, claim.SegmentID)
		}
		kind := domain.PatternKind(strings.TrimSpace(claim.Kind))
		if !kind.Valid() {
			return domain.MotionInference{}, domain.E(domain.CodeCapability,
				"interpretation pattern %d has unknown kind %q", i, claim.Kind)
		}
		behavior := strings.TrimSpace(claim.Behavior)
		if behavior == "" || strings.ContainsAny(behavior, " \t\n") {
			return domain.MotionInference{}, domain.E(domain.CodeCapability,
				"interpretation pattern %d has invalid behavior %q", i, claim.Behavior)
		}
		start, end := scene.Start, scene.End
		if claim.StartMS != nil {
			start = domain.Millis(*claim.StartMS)
		}
		if claim.EndMS != nil {
			end = domain.Millis(*claim.EndMS)
		}
		if start < scene.Start || end > scene.End || end <= start {
			return domain.MotionInference{}, domain.E(domain.CodeCapability,
				"interpretation pattern %d range %s-%s is outside scene %s (%s-%s)",
				i, start, end, scene.SegmentID, scene.Start, scene.End)
		}
		if claim.Confidence <= 0 || claim.Confidence > 1 {
			return domain.MotionInference{}, domain.E(domain.CodeCapability,
				"interpretation pattern %d confidence %v is outside (0,1]", i, claim.Confidence)
		}
		rationale := strings.TrimSpace(claim.Rationale)
		if rationale == "" {
			return domain.MotionInference{}, domain.E(domain.CodeCapability,
				"interpretation pattern %d has no rationale", i)
		}
		out.Patterns = append(out.Patterns, domain.InferredPattern{
			SegmentID: claim.SegmentID, Kind: kind, Behavior: behavior,
			Start: start, End: end, Confidence: claim.Confidence, Rationale: rationale,
		})
	}
	return out, nil
}

// Complete is the provider-neutral chat request used by new callers. It does
// not validate domain JSON; typed planners remain responsible for their own
// schemas and repair loops.
func (c *Client) Complete(ctx context.Context, in ports.LLMRequest) (ports.LLMResponse, error) {
	if err := ctx.Err(); err != nil {
		return ports.LLMResponse{}, domain.E(domain.CodeCanceled, "LLM request canceled").WithCause(err)
	}
	messages := make([]chatMessage, 0, len(in.Messages)+1)
	if strings.TrimSpace(in.System) != "" {
		messages = append(messages, chatMessage{Role: "system", Content: in.System})
	}
	for i, message := range in.Messages {
		role := strings.TrimSpace(message.Role)
		if role == "" {
			return ports.LLMResponse{}, domain.E(domain.CodeValidation, "LLM message %d has no role", i)
		}
		content, err := messageContent(message)
		if err != nil {
			return ports.LLMResponse{}, err
		}
		messages = append(messages, chatMessage{Role: role, Content: content})
	}
	if len(messages) == 0 {
		return ports.LLMResponse{}, domain.E(domain.CodeValidation, "LLM request has no messages")
	}
	temperature := 0.2
	if in.Temperature != nil {
		temperature = *in.Temperature
	}
	if temperature < 0 || temperature > 2 {
		return ports.LLMResponse{}, domain.E(domain.CodeValidation, "LLM temperature %g is outside 0-2", temperature)
	}
	req := chatRequest{Model: c.model, Messages: messages, Temperature: temperature, MaxTokens: in.MaxTokens}
	switch in.ResponseFormat {
	case "", "text":
	case "json":
		req.ResponseFormat = &chatResponseType{Type: "json_object"}
	case "json_schema":
		if !c.Capabilities().JSONSchema {
			return ports.LLMResponse{}, domain.E(domain.CodeCapability,
				"provider %s does not support json_schema response format", c.provider)
		}
	default:
		return ports.LLMResponse{}, domain.E(domain.CodeValidation,
			"unknown response format %q", in.ResponseFormat)
	}
	rawReq, err := json.Marshal(req)
	if err != nil {
		return ports.LLMResponse{}, domain.E(domain.CodeInternal, "encode LLM request: %v", err).WithCause(err)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(rawReq))
	if err != nil {
		return ports.LLMResponse{}, domain.E(domain.CodeInternal, "build LLM request: %v", err).WithCause(err)
	}
	c.applyHeaders(httpReq)
	resp, err := c.http.Do(httpReq)
	if err != nil {
		return ports.LLMResponse{}, domain.E(domain.CodeTransient, "LLM request to %s failed", c.provider).WithCause(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return ports.LLMResponse{}, domain.E(domain.CodeTransient, "read LLM response").WithCause(err)
	}
	if len(raw) > maxResponseBytes {
		return ports.LLMResponse{}, domain.E(domain.CodeCapability, "LLM response exceeds %d bytes", maxResponseBytes)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ports.LLMResponse{}, statusError(resp.StatusCode, raw)
	}
	var parsed chatResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return ports.LLMResponse{}, domain.E(domain.CodeCapability,
			"LLM endpoint returned invalid JSON: %v", err).WithCause(err)
	}
	if len(parsed.Choices) == 0 {
		return ports.LLMResponse{}, domain.E(domain.CodeCapability, "LLM response has no choices")
	}
	return ports.LLMResponse{
		Identity: c.Identity(),
		Content:  parsed.Choices[0].Message.Content,
		Usage: ports.LLMUsage{
			PromptTokens:     parsed.Usage.PromptTokens,
			CompletionTokens: parsed.Usage.CompletionTokens,
			TotalTokens:      parsed.Usage.TotalTokens,
		},
	}, nil
}

func messageContent(message ports.LLMMessage) (any, error) {
	if len(message.Images) == 0 {
		return message.Content, nil
	}
	parts := make([]any, 0, 1+len(message.Images))
	if message.Content != "" {
		parts = append(parts, textPart{Type: "text", Text: message.Content})
	}
	for i, image := range message.Images {
		url := strings.TrimSpace(image.URL)
		if url == "" {
			if len(image.Data) == 0 {
				return nil, domain.E(domain.CodeValidation, "LLM image %d has neither data nor URL", i)
			}
			media := image.MediaType
			if media == "" {
				media = "image/jpeg"
			}
			url = "data:" + media + ";base64," + base64.StdEncoding.EncodeToString(image.Data)
		}
		var part imagePart
		part.Type = "image_url"
		part.ImageURL.URL = url
		parts = append(parts, part)
	}
	return parts, nil
}

const systemPrompt = `You interpret motion in reference videos for a motion-design library.
You receive measured scene facts and, when present, keyframe images. Measured facts are authoritative: do not contradict or restate them as new discoveries.
Add only interpretations the deterministic facts cannot express, such as easing character, perceived intent, or a transition the measurements mislabel. Each claim must cite one supplied segment_id, stay inside that scene's time range, use a short machine behavior name (for example easing.cubic_out or transition.whip), and carry a confidence in (0,1].
Reply with one JSON object and no prose:
{"patterns":[{"segment_id":"...","kind":"easing|entrance|exit|transition|transformation|camera|timing","behavior":"...","start_ms":0,"end_ms":0,"confidence":0.6,"rationale":"..."}],"summary":"..."}
Never invent a segment, timestamp or observation. Return an empty patterns array when the measurements are sufficient.`

func stripFence(s string) string {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "```") {
		return s
	}
	s = strings.TrimPrefix(s, "```")
	s = strings.TrimPrefix(s, "json")
	if i := strings.LastIndex(s, "```"); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

func statusError(status int, body []byte) error {
	code := domain.CodeTransient
	switch {
	case status == http.StatusTooManyRequests:
		code = domain.CodeRateLimited
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		code = domain.CodeConfig
	case status >= 400 && status < 500:
		code = domain.CodeCapability
	}
	detail := strings.TrimSpace(string(body))
	if len(detail) > 500 {
		detail = detail[:500] + "…"
	}
	return domain.E(code, "interpretation endpoint returned HTTP %d", status).
		WithDetail("%s", fmt.Sprintf("%s", detail))
}

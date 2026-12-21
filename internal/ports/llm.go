package ports

import (
	"context"
	"encoding/json"
)

// LLMIdentity names the provider instance and model that produced a response.
// It is recorded with model output so a stage can be reproduced with the same
// binding (§13).
type LLMIdentity struct {
	Provider string
	Model    string
}

// LLMCapabilities describes what a provider can do before a request is sent.
// Capability mismatches must fail loudly rather than silently degrading
// (ADR-010). A provider that cannot stream leaves Streaming false and does not
// implement LLMStreamer.
type LLMCapabilities struct {
	StructuredOutput bool
	JSONSchema       bool
	Streaming        bool
	Vision           bool
	Tools            bool
}

// LLMImage is an image attached to a message. Data is encoded by the adapter;
// URL is for providers that accept a hosted image reference.
type LLMImage struct {
	MediaType string
	Data      []byte
	URL       string
}

// LLMMessage is one chat message. Images are attached to the message rather
// than the request so a provider can preserve conversation structure.
type LLMMessage struct {
	Role    string
	Content string
	Images  []LLMImage
}

// LLMRequest is the provider-neutral request. ResponseFormat is "text",
// "json" or "json_schema"; JSONSchema is required for the last. A nil
// Temperature uses the adapter's deterministic default.
type LLMRequest struct {
	System         string
	Messages       []LLMMessage
	Temperature    *float64
	MaxTokens      int
	ResponseFormat string
	JSONSchema     json.RawMessage
}

// LLMUsage reports token accounting when the provider supplies it. Zero values
// mean the provider did not report usage, not zero tokens.
type LLMUsage struct {
	PromptTokens     int
	CompletionTokens int
	TotalTokens      int
}

// LLMResponse is the provider's text plus provenance.
type LLMResponse struct {
	Identity LLMIdentity
	Content  string
	Usage    LLMUsage
}

// LLMDelta is one streamed text fragment.
type LLMDelta struct {
	Text string
}

// LLM is the generic text-generation port. Creative planning and motion
// interpretation remain separate domain ports; they are implemented on top of
// this transport rather than replacing it.
type LLM interface {
	Identity() LLMIdentity
	Capabilities() LLMCapabilities
	Complete(ctx context.Context, req LLMRequest) (LLMResponse, error)
}

// LLMStreamer is the optional streaming half of the port. Callers must check
// Capabilities().Streaming and the type assertion before relying on it.
type LLMStreamer interface {
	Stream(ctx context.Context, req LLMRequest) (LLMStream, error)
}

// LLMStream is a provider-neutral stream. Close releases the connection and is
// safe to call after an error.
type LLMStream interface {
	Recv() (LLMDelta, error)
	Close() error
}

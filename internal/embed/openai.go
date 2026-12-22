package embed

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"newton/internal/domain"
	"newton/internal/ports"
)

// OpenAIOptions configures an OpenAI-compatible /embeddings endpoint. The key
// arrives as a value resolved from the environment by the caller, never from a
// config file or log line.
type OpenAIOptions struct {
	BaseURL    string
	Model      string
	Revision   string
	Dim        int
	APIKey     string
	Timeout    time.Duration
	BatchSize  int
	HTTPClient *http.Client
}

// OpenAI implements ports.Embedder against an OpenAI-compatible embeddings
// endpoint. Vectors are returned in input order and normalised to unit length.
type OpenAI struct {
	endpoint  string
	model     string
	revision  string
	dim       int
	apiKey    string
	batchSize int
	http      *http.Client
}

var _ ports.Embedder = (*OpenAI)(nil)

const (
	defaultBatchSize  = 32
	maxEmbeddingBatch = 2048
	maxEmbeddingBytes = 128 << 20
)

// NewOpenAI validates the endpoint and returns an embedder.
func NewOpenAI(opts OpenAIOptions) (*OpenAI, error) {
	base := strings.TrimSpace(opts.BaseURL)
	if base == "" {
		return nil, domain.E(domain.CodeConfig, "no embedding endpoint is configured").
			WithHint("set [embed] base_url, model and dim in config.toml")
	}
	parsed, err := url.Parse(base)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return nil, domain.E(domain.CodeConfig, "embed.base_url %q is not an http(s) URL", base)
	}
	model := strings.TrimSpace(opts.Model)
	if model == "" {
		return nil, domain.E(domain.CodeConfig, "embed.model is empty").
			WithHint("set [embed] model in config.toml")
	}
	if opts.Dim <= 0 {
		return nil, domain.E(domain.CodeConfig, "embed.dim must be positive")
	}
	revision := strings.TrimSpace(opts.Revision)
	if revision == "" {
		revision = "1"
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: timeout}
	}
	batch := opts.BatchSize
	if batch <= 0 {
		batch = defaultBatchSize
	}
	if batch > maxEmbeddingBatch {
		batch = maxEmbeddingBatch
	}
	endpoint := strings.TrimRight(base, "/")
	if !strings.HasSuffix(endpoint, "/embeddings") {
		endpoint += "/embeddings"
	}
	return &OpenAI{
		endpoint: endpoint, model: model, revision: revision, dim: opts.Dim,
		apiKey: strings.TrimSpace(opts.APIKey), batchSize: batch, http: client,
	}, nil
}

func (o *OpenAI) Identity() ports.EmbedderIdentity {
	return ports.EmbedderIdentity{Model: o.model, Revision: o.revision, Dim: o.dim, Modality: "text"}
}

type embeddingRequest struct {
	Model string   `json:"model"`
	Input []string `json:"input"`
}

type embeddingResponse struct {
	Data []struct {
		Index     int       `json:"index"`
		Embedding []float32 `json:"embedding"`
	} `json:"data"`
}

// Embed sends texts in bounded batches and validates every returned vector.
func (o *OpenAI) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if err := ctx.Err(); err != nil {
		return nil, domain.E(domain.CodeCanceled, "embed: context done").WithCause(err)
	}
	out := make([][]float32, 0, len(texts))
	for start := 0; start < len(texts); start += o.batchSize {
		end := start + o.batchSize
		if end > len(texts) {
			end = len(texts)
		}
		batch, err := o.embedBatch(ctx, texts[start:end])
		if err != nil {
			return nil, err
		}
		out = append(out, batch...)
	}
	return out, nil
}

func (o *OpenAI) embedBatch(ctx context.Context, texts []string) ([][]float32, error) {
	body, err := json.Marshal(embeddingRequest{Model: o.model, Input: texts})
	if err != nil {
		return nil, domain.E(domain.CodeInternal, "encode embedding request: %v", err).WithCause(err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, domain.E(domain.CodeInternal, "build embedding request: %v", err).WithCause(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if o.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+o.apiKey)
	}
	resp, err := o.http.Do(req)
	if err != nil {
		return nil, domain.E(domain.CodeTransient, "embedding request failed").WithCause(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxEmbeddingBytes+1))
	if err != nil {
		return nil, domain.E(domain.CodeTransient, "read embedding response").WithCause(err)
	}
	if len(raw) > maxEmbeddingBytes {
		return nil, domain.E(domain.CodeCapability, "embedding response exceeds %d bytes", maxEmbeddingBytes)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, domain.E(domain.CodeTransient, "embedding endpoint returned HTTP %d", resp.StatusCode).
			WithDetail("%s", strings.TrimSpace(string(raw)))
	}
	var parsed embeddingResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, domain.E(domain.CodeCapability, "embedding endpoint returned invalid JSON: %v", err).WithCause(err)
	}
	if len(parsed.Data) != len(texts) {
		return nil, domain.E(domain.CodeCapability,
			"embedding endpoint returned %d vectors for %d inputs", len(parsed.Data), len(texts))
	}
	type item struct {
		index int
		vec   []float32
	}
	items := make([]item, len(texts))
	seen := make([]bool, len(texts))
	for i, d := range parsed.Data {
		idx := d.Index
		if idx < 0 || idx >= len(texts) {
			// Some compatible endpoints omit or zero-fill index. Fall back to
			// response order only when every index is absent/zero.
			idx = i
		}
		if seen[idx] {
			return nil, domain.E(domain.CodeCapability, "embedding endpoint returned duplicate index %d", idx)
		}
		if len(d.Embedding) != o.dim {
			return nil, domain.E(domain.CodeCapability,
				"embedding endpoint returned dimension %d, expected %d", len(d.Embedding), o.dim)
		}
		for _, v := range d.Embedding {
			if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
				return nil, domain.E(domain.CodeCapability, "embedding endpoint returned a non-finite value")
			}
		}
		vec := append([]float32(nil), d.Embedding...)
		normalise(vec)
		items[idx] = item{index: idx, vec: vec}
		seen[idx] = true
	}
	sort.Slice(items, func(i, j int) bool { return items[i].index < items[j].index })
	out := make([][]float32, len(items))
	for i, it := range items {
		if !seen[it.index] || it.vec == nil {
			return nil, domain.E(domain.CodeCapability, "embedding endpoint omitted index %d", it.index)
		}
		out[i] = it.vec
	}
	return out, nil
}

// String redacts nothing because the API key is never part of the value.
func (o *OpenAI) String() string {
	return fmt.Sprintf("embed.OpenAI(model=%s,rev=%s,dim=%s)", o.model, o.revision, strconv.Itoa(o.dim))
}

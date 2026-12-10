package openaicompat

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"newton/internal/domain"
)

// The creative prompts request only documents that conform to domain types.
// The adapter does not repair, invent or interpret prose: malformed output is a
// capability error for app to retry or reject.

const directionSystemPrompt = `You are Newton's creative director. Return one JSON object only.

The object must have exactly these fields:
name, thesis, visual_language (array of short strings), pacing,
transitions, typography, composition, narrative, decisions.

pacing: {character, cuts_per_ten_seconds, cut_on_beat}
transitions: [{kind, use}] where kind is a short token such as cut, fade, slide or match_cut
typography: {strategy, display_role, body_role}
composition: {strategy, grid, negative_space}
narrative: [{intent, summary, share}] where intent is establish|reveal|prove|transition|close and shares sum to 1
decisions: [{area, choice, rationale, recipe_ids?, pattern_ids?, primitives?}]

Rules:
- Use every area exactly at least once: visual_language, pacing, transitions, typography, composition, narrative.
- Cite only recipe_ids, pattern_ids and primitive names present in the supplied request.
- Never invent a reference, citation, asset, observation or capability.
- Do not output code, shell commands, scripts, URLs to fetch, or prose outside the JSON object.
- The response must be one JSON object, not a markdown fence.`

const storyboardSystemPrompt = `You are Newton's storyboard planner. Return one JSON object only.

The object is a scene_graph with exactly these fields:
schema_version (1), assets (optional), scenes, transitions (optional).

scene: {id, intent, summary, duration_ms, background, layers, motion, recipes}
- id is a short token, unique.
- intent is establish|reveal|prove|transition|close.
- background is a token such as bg, surface, ink or a #RRGGBB value.
- layers is a non-empty array.
- motion and recipes are arrays; both may be empty.

layer: {id, kind, asset_id?, box:{x,y,w,h}, z, opacity, text?}
- kind is text|image|shape|group.
- box coordinates are normalised [0,1] and must stay inside the frame.
- text layers need text:{content,font,color,size,align}; font, color and align are token roles.
- image layers need asset_id naming a declared asset.

motion: {primitive, target_layer_id, params, start_ms, end_ms, easing}
recipes: {recipe_id, target_layer_id, duration_ms, slots}

transition: {from_scene_id, to_scene_id, kind, duration_ms}

Rules:
- Use only primitives and recipes present in the request. Use only declared assets.
- Scene durations must sum to the brief duration within two frames.
- Motion and recipe windows must lie inside their scene.
- Do not add fields, code, shell commands, scripts, or capabilities not in the schema.
- The response must be one JSON object, not a markdown fence.`

// Name identifies the configured model for stored provenance.
func (c *Client) Name() string { return c.model }

// ProposeDirection calls the configured endpoint once. Validation and bounded
// retries belong to app.
func (c *Client) ProposeDirection(ctx context.Context, request domain.DirectionRequest) (domain.DirectionProposal, error) {
	body, err := c.completeJSON(ctx, directionSystemPrompt, request, 0.4)
	if err != nil {
		return domain.DirectionProposal{}, err
	}
	var proposal domain.DirectionProposal
	if err := json.Unmarshal(body, &proposal); err != nil {
		return domain.DirectionProposal{}, domain.E(domain.CodeCapability,
			"direction response was not the requested JSON object: %v", err).WithCause(err)
	}
	return proposal, nil
}

// DraftStoryboard calls the configured endpoint once. The graph is not trusted
// until app has validated every invariant and reference.
func (c *Client) DraftStoryboard(ctx context.Context, request domain.StoryboardRequest) (domain.SceneGraph, error) {
	body, err := c.completeJSON(ctx, storyboardSystemPrompt, request, 0.2)
	if err != nil {
		return domain.SceneGraph{}, err
	}
	var graph domain.SceneGraph
	if err := json.Unmarshal(body, &graph); err != nil {
		return domain.SceneGraph{}, domain.E(domain.CodeCapability,
			"storyboard response was not the requested JSON object: %v", err).WithCause(err)
	}
	return graph, nil
}

func (c *Client) completeJSON(ctx context.Context, system string, input any, temperature float64) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, domain.E(domain.CodeCanceled, "creative request canceled").WithCause(err)
	}
	user, err := json.Marshal(input)
	if err != nil {
		return nil, domain.E(domain.CodeInternal, "encode creative request: %v", err).WithCause(err)
	}
	req := chatRequest{
		Model: c.model,
		Messages: []chatMessage{
			{Role: "system", Content: system},
			{Role: "user", Content: string(user)},
		},
		Temperature: temperature,
	}
	req.ResponseFormat.Type = "json_object"
	rawReq, err := json.Marshal(req)
	if err != nil {
		return nil, domain.E(domain.CodeInternal, "encode creative HTTP request: %v", err).WithCause(err)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(rawReq))
	if err != nil {
		return nil, domain.E(domain.CodeInternal, "build creative request: %v", err).WithCause(err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	resp, err := c.http.Do(httpReq)
	if err != nil {
		return nil, domain.E(domain.CodeTransient, "creative request failed").WithCause(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, domain.E(domain.CodeTransient, "read creative response").WithCause(err)
	}
	if len(raw) > maxResponseBytes {
		return nil, domain.E(domain.CodeCapability, "creative response exceeds %d bytes", maxResponseBytes)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, statusError(resp.StatusCode, raw)
	}
	var parsed chatResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, domain.E(domain.CodeCapability,
			"creative endpoint returned invalid JSON: %v", err).WithCause(err)
	}
	if len(parsed.Choices) == 0 {
		return nil, domain.E(domain.CodeCapability, "creative response has no choices")
	}
	content := strings.TrimSpace(stripFence(parsed.Choices[0].Message.Content))
	if content == "" {
		return nil, domain.E(domain.CodeCapability, "creative response is empty")
	}
	if len(content) > maxResponseBytes {
		return nil, domain.E(domain.CodeCapability, "creative content exceeds %d bytes", maxResponseBytes)
	}
	if !json.Valid([]byte(content)) {
		return nil, domain.E(domain.CodeCapability, "creative content is not valid JSON")
	}
	return []byte(content), nil
}

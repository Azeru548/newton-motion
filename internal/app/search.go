package app

import (
	"context"
	"encoding/json"
	"sort"
	"strings"

	"newton/internal/domain"
	"newton/internal/ports"
)

// SearchFilters are the symbolic predicates §8.3 requires, resolved in SQL and
// Go before ranking. Vector ranking never overrides a filter: a hit either
// satisfies every predicate or is not a candidate.
type SearchFilters struct {
	Motion        string
	ShotSize      string
	MinDurationMS int64
	MaxDurationMS int64
	Dark          bool
	Text          bool
	Speech        bool
}

// SearchRequest is one retrieval.
type SearchRequest struct {
	ProjectRef string
	Query      string
	K          int
	Filters    SearchFilters
}

// SearchHit is one cited scene. The citation is the resolvable id §8.3 asks
// for: ref:<id>#<start>-<end>/<segment>.
type SearchHit struct {
	ReferenceID string  `json:"reference_id"`
	SegmentID   string  `json:"segment_id"`
	Citation    string  `json:"citation"`
	Source      string  `json:"source,omitempty"`
	StartMS     int64   `json:"start_ms"`
	EndMS       int64   `json:"end_ms"`
	DurationMS  int64   `json:"duration_ms"`
	Motion      string  `json:"motion"`
	ShotSize    string  `json:"shot_size"`
	Score       float64 `json:"score"`
	Dark        bool    `json:"dark,omitempty"`
	Text        bool    `json:"text,omitempty"`
	Speech      bool    `json:"speech,omitempty"`
	Summary     string  `json:"summary,omitempty"`
}

// SearchResult is the ordered answer plus the diagnostic counts that make a
// filter surprise debuggable.
type SearchResult struct {
	Query      string      `json:"query"`
	Candidates int         `json:"candidates"`
	Returned   int         `json:"returned"`
	Hits       []SearchHit `json:"hits"`
}

// Search retrieves scenes from a project's reference library.
//
// The exact vector adapter accepts an id set and never a predicate. This method
// is therefore the only place filters exist: it resolves them to segment ids,
// then asks the index to rank inside that set. An empty query returns the
// filtered scenes in reference/ordinal order without touching the embedder.
func (s *Service) Search(ctx context.Context, req SearchRequest) (SearchResult, error) {
	if err := ctx.Err(); err != nil {
		return SearchResult{}, domain.E(domain.CodeCanceled, "search: context done").WithCause(err)
	}
	projectRef := strings.TrimSpace(req.ProjectRef)
	if projectRef == "" {
		projectRef = s.cfg.Config.Project.ID
	}
	project, err := s.OpenProject(ctx, projectRef)
	if err != nil {
		return SearchResult{}, err
	}
	db, err := s.DB(ctx)
	if err != nil {
		return SearchResult{}, err
	}
	refs, err := db.References().List(ctx, project.ID)
	if err != nil {
		return SearchResult{}, err
	}
	k := req.K
	if k <= 0 {
		k = 10
	}
	if k > 100 {
		k = 100
	}
	result := SearchResult{Query: strings.TrimSpace(req.Query)}

	type candidate struct {
		ref     domain.Reference
		segment domain.Segment
		scene   domain.SceneAnalysis
	}
	var candidates []candidate
	for _, ref := range refs {
		segments, err := db.Segments().ListForReference(ctx, ref.ID)
		if err != nil {
			return SearchResult{}, err
		}
		observations, err := db.Observations().ListForReference(ctx, ref.ID)
		if err != nil {
			return SearchResult{}, err
		}
		scenes := make(map[string]domain.SceneAnalysis)
		for _, obs := range observations {
			if obs.Kind != domain.ObservationComposition {
				continue
			}
			var scene domain.SceneAnalysis
			if err := json.Unmarshal(obs.Payload, &scene); err != nil {
				return SearchResult{}, domain.E(domain.CodeInternal,
					"decode scene %s: %v", obs.SegmentID, err).WithCause(err)
			}
			scenes[obs.SegmentID] = scene
		}
		for _, segment := range segments {
			if segment.Kind != domain.SegmentShot {
				continue
			}
			scene, ok := scenes[segment.ID]
			if !ok {
				continue
			}
			if !matchesFilters(segment, scene, req.Filters) {
				continue
			}
			candidates = append(candidates, candidate{ref: ref, segment: segment, scene: scene})
		}
	}
	result.Candidates = len(candidates)

	if result.Query == "" {
		sort.SliceStable(candidates, func(i, j int) bool {
			if candidates[i].ref.CreatedAt != candidates[j].ref.CreatedAt {
				return candidates[i].ref.CreatedAt > candidates[j].ref.CreatedAt
			}
			if candidates[i].ref.ID != candidates[j].ref.ID {
				return candidates[i].ref.ID < candidates[j].ref.ID
			}
			return candidates[i].segment.Range.Start < candidates[j].segment.Range.Start
		})
		for i, c := range candidates {
			if i >= k {
				break
			}
			result.Hits = append(result.Hits, makeHit(c.ref, c.segment, c.scene, 0))
		}
		result.Returned = len(result.Hits)
		return result, nil
	}

	index, embedder, err := s.vectorIndex(ctx)
	if err != nil {
		return SearchResult{}, err
	}
	vectors, err := embedder.Embed(ctx, []string{result.Query})
	if err != nil {
		return SearchResult{}, err
	}
	ids := make([]string, len(candidates))
	byID := make(map[string]candidate, len(candidates))
	for i, c := range candidates {
		ids[i] = c.segment.ID
		byID[c.segment.ID] = c
	}
	// Hybrid retrieval: vector KNN and FTS5 BM25 each rank inside the same
	// filter-resolved id set, then reciprocal-rank fusion combines them without
	// comparing incomparable raw scores. FTS failure is not silently hidden;
	// the index is created on demand by ftsIndex.
	retrieveK := k * 2
	if retrieveK > 100 {
		retrieveK = 100
	}
	vectorHits, err := index.Query(ctx, ports.VectorQuery{
		Vector: vectors[0], K: retrieveK, IDs: ids, OwnerKind: ports.OwnerSegment,
	})
	if err != nil {
		return SearchResult{}, err
	}
	searchIndex, err := s.ftsIndex(ctx)
	if err != nil {
		return SearchResult{}, err
	}
	lexicalHits, err := searchIndex.Query(ctx, ports.OwnerSegment, result.Query, ids, retrieveK)
	if err != nil {
		return SearchResult{}, err
	}
	const rrfK = 60.0
	scores := make(map[string]float64, len(vectorHits)+len(lexicalHits))
	for _, hit := range vectorHits {
		scores[hit.OwnerID] += 1.0 / (rrfK + float64(hit.Rank))
	}
	for _, hit := range lexicalHits {
		scores[hit.OwnerID] += 1.0 / (rrfK + float64(hit.Rank))
	}
	type fusedHit struct {
		id    string
		score float64
	}
	fused := make([]fusedHit, 0, len(scores))
	for id, score := range scores {
		fused = append(fused, fusedHit{id: id, score: score})
	}
	sort.SliceStable(fused, func(i, j int) bool {
		if fused[i].score != fused[j].score {
			return fused[i].score > fused[j].score
		}
		return fused[i].id < fused[j].id
	})
	for i, hit := range fused {
		if i >= k {
			break
		}
		c, ok := byID[hit.id]
		if !ok {
			continue
		}
		result.Hits = append(result.Hits, makeHit(c.ref, c.segment, c.scene, round3(hit.score)))
	}
	result.Returned = len(result.Hits)
	return result, nil
}

func makeHit(ref domain.Reference, segment domain.Segment, scene domain.SceneAnalysis, score float64) SearchHit {
	return SearchHit{
		ReferenceID: ref.ID.String(),
		SegmentID:   segment.ID,
		Citation:    segment.Citation(),
		Source:      ref.SourceURI,
		StartMS:     int64(segment.Range.Start),
		EndMS:       int64(segment.Range.End),
		DurationMS:  int64(segment.Duration()),
		Motion:      string(scene.Motion.Category),
		ShotSize:    string(scene.Composition.ShotSize),
		Score:       score,
		Dark:        hasTag(scene.Tags, "palette:dark"),
		Text:        scene.Text.Present,
		Speech:      scene.Audio.HasSpeech,
		Summary:     scene.Summary(),
	}
}

func matchesFilters(segment domain.Segment, scene domain.SceneAnalysis, f SearchFilters) bool {
	duration := int64(segment.Duration())
	if f.MinDurationMS > 0 && duration < f.MinDurationMS {
		return false
	}
	if f.MaxDurationMS > 0 && duration > f.MaxDurationMS {
		return false
	}
	if f.Motion != "" && !matchesMotion(f.Motion, string(scene.Motion.Category)) {
		return false
	}
	if f.ShotSize != "" && !strings.EqualFold(f.ShotSize, string(scene.Composition.ShotSize)) {
		return false
	}
	if f.Dark && !hasTag(scene.Tags, "palette:dark") {
		return false
	}
	if f.Text && !scene.Text.Present {
		return false
	}
	if f.Speech && !scene.Audio.HasSpeech {
		return false
	}
	return true
}

// matchesMotion accepts an exact category or a family prefix, so `pan` matches
// both pan_l and pan_r without inventing aliases for every direction.
func matchesMotion(want, category string) bool {
	want = strings.ToLower(strings.TrimSpace(want))
	if want == "" {
		return true
	}
	category = strings.ToLower(category)
	return category == want || strings.HasPrefix(category, want+"_")
}

func hasTag(tags []string, want string) bool {
	for _, tag := range tags {
		if tag == want {
			return true
		}
	}
	return false
}

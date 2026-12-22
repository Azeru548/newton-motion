package app

import (
	"context"
	"os"
	"strconv"
	"strings"
	"time"

	"newton/internal/config"
	"newton/internal/domain"
	"newton/internal/embed"
	"newton/internal/index/fts"
	"newton/internal/index/vec"
	"newton/internal/index/vec0"
	"newton/internal/obs"
	"newton/internal/ports"
)

// hashEmbedderIdentity is the Phase 1 embedder identity. It is a function
// rather than a constant so the index and the embedding rows can never disagree
// about the shape.
func hashEmbedderIdentity() ports.EmbedderIdentity {
	return embed.NewHash(embed.DefaultDim).Identity()
}

// embedderIdentity returns the configured embedder identity without requiring a
// credential, so delete and diagnostics can address rows even when the key is
// absent.
func (s *Service) embedderIdentity() ports.EmbedderIdentity {
	cfg := s.cfg.Config.Embed
	if !cfg.Enabled() {
		return hashEmbedderIdentity()
	}
	dim := cfg.Dim
	if dim <= 0 {
		dim = embed.DefaultDim
	}
	revision := strings.TrimSpace(cfg.Revision)
	if revision == "" {
		revision = "1"
	}
	return ports.EmbedderIdentity{
		Model: strings.TrimSpace(cfg.Model), Revision: revision, Dim: dim, Modality: "text",
	}
}

// newEmbedder builds the configured embedder. With no [embed] endpoint it
// returns the deterministic hash embedder; with one it requires the named
// credential variable and never echoes the secret.
func (s *Service) newEmbedder() (ports.Embedder, error) {
	cfg := s.cfg.Config.Embed
	if !cfg.Enabled() {
		return embed.NewHash(embed.DefaultDim), nil
	}
	key := ""
	if strings.TrimSpace(cfg.APIKeyEnv) != "" {
		key = strings.TrimSpace(os.Getenv(cfg.APIKeyEnv))
		if key == "" {
			return nil, domain.E(domain.CodeConfig,
				"embedding endpoint needs credentials but %s is not set", cfg.APIKeyEnv).
				WithHint("export %s or set embed.api_key_env", cfg.APIKeyEnv)
		}
		obs.AddSecret(key)
	}
	return embed.NewOpenAI(embed.OpenAIOptions{
		BaseURL: cfg.BaseURL, Model: cfg.Model, Revision: cfg.Revision,
		Dim: cfg.Dim, APIKey: key, Timeout: time.Duration(cfg.TimeoutMS) * time.Millisecond,
	})
}

// vectorIndex returns the configured vector index ensured for the configured
// embedder. Exact is the default; vec0 is the optional sqlite-vec adapter.
func (s *Service) vectorIndex(ctx context.Context) (ports.VectorIndex, ports.Embedder, error) {
	embedder, err := s.newEmbedder()
	if err != nil {
		return nil, nil, err
	}
	db, err := s.DB(ctx)
	if err != nil {
		return nil, nil, err
	}
	backend := s.cfg.Config.Index.VectorBackend
	if backend == "" {
		backend = config.VectorExact
	}
	key := string(backend) + "|" + embedder.Identity().Model + "|" +
		embedder.Identity().Revision + "|" + strconv.Itoa(embedder.Identity().Dim)
	s.indexMu.Lock()
	if s.idx == nil || s.idxKey != key {
		switch backend {
		case config.VectorExact:
			s.idx = vec.New(db)
		case config.VectorVec0:
			s.idx = vec0.New(db)
		default:
			s.indexMu.Unlock()
			return nil, nil, domain.E(domain.CodeCapability,
				"vector backend %q is not implemented", backend).
				WithHint("set index.vector_backend = %q or %q", config.VectorExact, config.VectorVec0)
		}
		s.idxKey = key
	}
	index := s.idx
	s.indexMu.Unlock()
	if err := index.Ensure(ctx, embedder.Identity()); err != nil {
		return nil, nil, err
	}
	return index, embedder, nil
}

// ftsIndex returns the derived full-text index, creating its tables on first
// use. It shares the service's database handle.
func (s *Service) ftsIndex(ctx context.Context) (*fts.Index, error) {
	db, err := s.DB(ctx)
	if err != nil {
		return nil, err
	}
	s.indexMu.Lock()
	if s.ftsIdx == nil {
		s.ftsIdx = fts.New(db)
	}
	index := s.ftsIdx
	s.indexMu.Unlock()
	if err := index.Ensure(ctx); err != nil {
		return nil, err
	}
	return index, nil
}

// sceneEmbeddingText turns a scene into the text the index embeds. It includes
// the transcript slice because that is the only free-text signal Phase 1 has.
func sceneEmbeddingText(scene domain.SceneAnalysis) string {
	parts := []string{
		"shot", string(scene.Composition.ShotSize),
		"motion", string(scene.Motion.Category),
		"energy", energyWord(scene.Energy.Mean),
		string(scene.TransitionIn), string(scene.TransitionOut),
		strings.Join(scene.Tags, " "),
		strings.Join(scene.Composition.DominantColors, " "),
		scene.Audio.Speech,
	}
	return strings.Join(parts, " ")
}

func sceneSearchDocs(ids []string, scenes []domain.SceneAnalysis) []fts.Doc {
	docs := make([]fts.Doc, 0, len(scenes))
	for i, scene := range scenes {
		if i >= len(ids) {
			break
		}
		docs = append(docs, fts.Doc{
			OwnerKind: ports.OwnerSegment, OwnerID: ids[i], Text: sceneEmbeddingText(scene),
		})
	}
	return docs
}

func energyWord(v float64) string {
	switch {
	case v < 0.02:
		return "low"
	case v < 0.08:
		return "medium"
	default:
		return "high"
	}
}

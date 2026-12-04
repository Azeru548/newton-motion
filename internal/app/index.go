package app

import (
	"context"
	"strings"

	"newton/internal/config"
	"newton/internal/domain"
	"newton/internal/embed"
	"newton/internal/index/vec"
	"newton/internal/ports"
)

// hashEmbedderIdentity is the Phase 1 embedder identity. It is a function
// rather than a constant so the index and the embedding rows can never disagree
// about the shape.
func hashEmbedderIdentity() ports.EmbedderIdentity {
	return embed.NewHash(embed.DefaultDim).Identity()
}

// vectorIndex returns the exact index loaded for the Phase 1 embedder. Ensured
// once per service; a later Upsert reloads it.
func (s *Service) vectorIndex(ctx context.Context) (*vec.Exact, ports.Embedder, error) {
	if backend := s.cfg.Config.Index.VectorBackend; backend != config.VectorExact {
		return nil, nil, domain.E(domain.CodeCapability,
			"vector backend %q is not implemented", backend).
			WithHint("set index.vector_backend = %q", config.VectorExact)
	}
	db, err := s.DB(ctx)
	if err != nil {
		return nil, nil, err
	}
	embedder := embed.NewHash(embed.DefaultDim)
	s.indexMu.Lock()
	if s.idx == nil {
		s.idx = vec.New(db)
	}
	index := s.idx
	s.indexMu.Unlock()
	if err := index.Ensure(ctx, embedder.Identity()); err != nil {
		return nil, nil, err
	}
	return index, embedder, nil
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

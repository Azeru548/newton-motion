package ports

import (
	"context"

	"newton/internal/domain"
)

// MotionInterpreter is the optional model adapter used by `knowledge extract
// --interpret`. It receives measured scenes (and keyframes where the adapter
// supports images) and returns claims the application validates and stores as
// inferred. The port never exposes a key and never lets a caller mark a model
// claim as an observation.
type MotionInterpreter interface {
	Interpret(ctx context.Context, input domain.MotionInferenceInput) (domain.MotionInference, error)
}

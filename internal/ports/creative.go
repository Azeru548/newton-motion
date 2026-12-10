package ports

import (
	"context"

	"newton/internal/domain"
)

// CreativePlanner is the narrow model boundary for Phase 3. It proposes typed
// direction and storyboard drafts; it never writes persistence, resolves
// references, or decides whether a proposal is valid. The application retries
// bounded validation failures and owns every acceptance decision.
type CreativePlanner interface {
	Name() string
	ProposeDirection(ctx context.Context, request domain.DirectionRequest) (domain.DirectionProposal, error)
	DraftStoryboard(ctx context.Context, request domain.StoryboardRequest) (domain.SceneGraph, error)
}

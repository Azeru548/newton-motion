// Package app holds Newton's use cases. It is where orchestration lives: the
// order of operations, the transaction boundaries, the compensating actions and
// the checks doctor assembles. It exposes nothing about how a command is
// spelled or rendered — that is iface/cli's job (NEWTON_ARCHITECTURE.md §4.2).
//
// Phase 0's use cases are `init` (create a project) and `doctor` (report
// health). Both need the store, the blob store, the loaded configuration and
// the clock, so the service assembles them once and refuses to start with a
// missing dependency rather than panicking at first use.
package app

import (
	"context"
	"errors"
	"os"
	"sync"

	"newton/internal/config"
	"newton/internal/domain"
	"newton/internal/index/fts"
	"newton/internal/ports"
	"newton/internal/store/blob"
	"newton/internal/store/sqlite"
)

// Deps are the service's collaborators. Config carries the resolved
// configuration and its paths; Clock is required; Blobs defaults to the local
// content-addressed store under Paths.Blobs.
//
// Prober and Media are optional adapter overrides. Production leaves them nil
// and the service resolves FFprobe/FFmpeg on first use, so a command that never
// probes works on a machine without FFmpeg. Tests inject fakes.
type Deps struct {
	Clock   ports.Clock
	Config  config.Resolved
	Blobs   ports.BlobStore
	Prober  ports.Prober
	Media   MediaOps
	Planner ports.CreativePlanner
	// Agents and LLM are optional orchestration overrides. Production leaves
	// them nil and resolves the configured registries on first use; tests
	// inject deterministic fakes.
	Agents AgentRunner
	LLM    LLMBinder
}

// AgentRunner is the terminal-agent surface orchestration depends on. The
// configured agents.Registry satisfies it; tests substitute a fake.
type AgentRunner interface {
	List(ctx context.Context) []ports.AgentInfo
	Run(ctx context.Context, name string, task ports.AgentTask) (ports.AgentResult, error)
}

// LLMBinding is one role resolved to a provider adapter and model.
type LLMBinding struct {
	Role     string
	Provider string
	Model    string
	LLM      ports.LLM
}

// LLMBinder resolves configured role names for provider tasks.
type LLMBinder interface {
	Resolve(role string) (LLMBinding, error)
}

// Service is the application core for one invocation. It is safe for
// concurrent use; the database handle is opened at most once.
type Service struct {
	clock   ports.Clock
	cfg     config.Resolved
	paths   config.Paths
	blobs   ports.BlobStore
	prober  ports.Prober
	media   MediaOps
	planner ports.CreativePlanner
	agents  AgentRunner
	llm     LLMBinder

	mu sync.Mutex
	db *sqlite.DB

	indexMu sync.Mutex
	idx     ports.VectorIndex
	idxKey  string
	ftsIdx  *fts.Index
}

// New validates the dependencies and returns the service. It performs no I/O:
// a command that only prints configuration must not create a database.
func New(deps Deps) (*Service, error) {
	if deps.Clock == nil {
		return nil, domain.E(domain.CodeInternal, "app: a clock is required")
	}
	paths := deps.Config.Paths
	if paths.Home == "" {
		return nil, domain.E(domain.CodeInternal, "app: the resolved configuration has no home directory")
	}
	blobsStore := deps.Blobs
	if blobsStore == nil {
		blobsStore = blob.New(paths.Blobs)
	}
	return &Service{
		clock: deps.Clock, cfg: deps.Config, paths: paths, blobs: blobsStore,
		prober: deps.Prober, media: deps.Media, planner: deps.Planner,
		agents: deps.Agents, llm: deps.LLM,
	}, nil
}

// Config returns the resolved configuration the service was built with.
func (s *Service) Config() config.Resolved { return s.cfg }

// Paths returns the on-disk layout the service writes to.
func (s *Service) Paths() config.Paths { return s.paths }

// Blobs returns the artifact store.
func (s *Service) Blobs() ports.BlobStore { return s.blobs }

// Clock returns the injected clock.
func (s *Service) Clock() ports.Clock { return s.clock }

// DB opens, migrates and caches the library. The home directory is created
// here rather than in the store: the store never creates directories, so a
// read-only command that only resolves paths touches nothing.
func (s *Service) DB(ctx context.Context) (*sqlite.DB, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db != nil {
		return s.db, nil
	}
	if err := os.MkdirAll(s.paths.Home, 0o755); err != nil {
		return nil, domain.E(domain.CodeInternal, "create state directory %s", s.paths.Home).
			WithCause(err)
	}
	db, err := sqlite.Open(ctx, sqlite.Options{Path: s.paths.Database, Clock: s.clock})
	if err != nil {
		return nil, err
	}
	if err := db.Migrate(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	s.db = db
	return db, nil
}

// Close releases the database handle. It is safe to call when DB was never
// opened.
func (s *Service) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil
	}
	err := s.db.Close()
	s.db = nil
	return err
}

// firstMessage renders a typed error's message without its code prefix, which
// is what doctor records as a check detail.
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

// hintOf returns the typed error's hint, or "" when there is none.
func hintOf(err error) string {
	var typed *domain.Error
	if errors.As(err, &typed) {
		return typed.Hint
	}
	return ""
}

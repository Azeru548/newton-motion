package sqlite

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"newton/internal/domain"
	"newton/internal/ports/fakes"
)

func sampleProject(t *testing.T, clock interface{ Now() time.Time }, name string) domain.Project {
	t.Helper()
	now := domain.Millis(clock.Now().UnixMilli())
	return domain.Project{
		ID:        domain.NewProjectID(),
		Name:      name,
		Rate:      domain.Rate{Num: 30000, Den: 1001},
		Width:     1920,
		Height:    1080,
		Tokens:    domain.DefaultTheme(1920, 1080),
		Status:    domain.StatusDraft,
		CreatedAt: now,
		UpdatedAt: now,
	}
}

func TestProjectRoundTrip(t *testing.T) {
	db := migratedTestDB(t)
	ctx := context.Background()
	repo := db.Projects()

	leaseUntil := domain.Millis(fixedTime.Add(time.Minute).UnixMilli())
	want := sampleProject(t, db.Clock(), "headphones-launch")
	want.Status = domain.StatusDirecting
	want.LeaseOwner = "worker-1"
	want.LeaseUntil = &leaseUntil

	if err := repo.Create(ctx, want); err != nil {
		t.Fatalf("Create: %v", err)
	}
	got, err := repo.Get(ctx, want.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.ID != want.ID || got.Name != want.Name || got.Rate != want.Rate {
		t.Errorf("identity mismatch: %+v", got)
	}
	if got.Width != want.Width || got.Height != want.Height {
		t.Errorf("dimensions = %dx%d, want %dx%d", got.Width, got.Height, want.Width, want.Height)
	}
	if got.Status != want.Status || got.LeaseOwner != want.LeaseOwner {
		t.Errorf("status/lease = %q/%q, want %q/%q", got.Status, got.LeaseOwner, want.Status, want.LeaseOwner)
	}
	if got.LeaseUntil == nil || *got.LeaseUntil != leaseUntil {
		t.Errorf("lease_until = %v, want %v", got.LeaseUntil, leaseUntil)
	}
	if got.CreatedAt != want.CreatedAt || got.UpdatedAt != want.UpdatedAt {
		t.Errorf("timestamps = %d/%d, want %d/%d",
			got.CreatedAt, got.UpdatedAt, want.CreatedAt, want.UpdatedAt)
	}
	if err := got.Validate(); err != nil {
		t.Errorf("round-tripped project is invalid: %v", err)
	}
	// The theme must survive the explicit mapping, including its slice field.
	if len(got.Tokens.Type.Scale) != len(want.Tokens.Type.Scale) ||
		got.Tokens.Palette != want.Tokens.Palette ||
		got.Tokens.Motion != want.Tokens.Motion ||
		got.Tokens.Grid != want.Tokens.Grid ||
		got.Tokens.Type.Display != want.Tokens.Type.Display {
		t.Errorf("theme did not round-trip: %+v", got.Tokens)
	}
}

func TestCreateDuplicateNameIsConflict(t *testing.T) {
	db := migratedTestDB(t)
	ctx := context.Background()
	first := sampleProject(t, db.Clock(), "Demo")
	if err := db.Projects().Create(ctx, first); err != nil {
		t.Fatalf("Create: %v", err)
	}
	second := sampleProject(t, db.Clock(), "demo")
	err := db.Projects().Create(ctx, second)
	if !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("duplicate name error = %v, want CodeConflict", err)
	}
	var typed *domain.Error
	if !errors.As(err, &typed) || typed.Hint == "" {
		t.Fatalf("conflict error = %v, want a hint", err)
	}
}

func TestCreateRejectsInvalidProject(t *testing.T) {
	db := migratedTestDB(t)
	bad := sampleProject(t, db.Clock(), "")
	bad.Rate = domain.Rate{Num: 0, Den: 1}
	err := db.Projects().Create(context.Background(), bad)
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("Create of an invalid project = %v, want CodeValidation", err)
	}
	// All failures are joined, so the caller sees the name and the rate.
	if !strings.Contains(err.Error(), "project.name") || !strings.Contains(err.Error(), "project.fps") {
		t.Fatalf("validation error = %v, want both fields named", err)
	}
}

func TestGetMissingIsNotFound(t *testing.T) {
	db := migratedTestDB(t)
	_, err := db.Projects().Get(context.Background(), domain.NewProjectID())
	if !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("Get of a missing project = %v, want CodeNotFound", err)
	}
}

func TestGetByNameIsCaseInsensitive(t *testing.T) {
	db := migratedTestDB(t)
	ctx := context.Background()
	want := sampleProject(t, db.Clock(), "Brand Film")
	if err := db.Projects().Create(ctx, want); err != nil {
		t.Fatalf("Create: %v", err)
	}
	got, err := db.Projects().GetByName(ctx, "brand FILM")
	if err != nil {
		t.Fatalf("GetByName: %v", err)
	}
	if got.ID != want.ID {
		t.Fatalf("GetByName returned %s, want %s", got.ID, want.ID)
	}
	if _, err := db.Projects().GetByName(ctx, "absent"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("GetByName(absent) = %v, want CodeNotFound", err)
	}
}

func TestListOrdersByCreation(t *testing.T) {
	db := migratedTestDB(t)
	ctx := context.Background()
	clock := db.Clock().(*fakes.FixedClock)

	first := sampleProject(t, clock, "first")
	if err := db.Projects().Create(ctx, first); err != nil {
		t.Fatalf("Create first: %v", err)
	}
	clock.Advance(time.Second)
	second := sampleProject(t, clock, "second")
	if err := db.Projects().Create(ctx, second); err != nil {
		t.Fatalf("Create second: %v", err)
	}

	projects, err := db.Projects().List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(projects) != 2 {
		t.Fatalf("List returned %d projects, want 2", len(projects))
	}
	if projects[0].ID != first.ID || projects[1].ID != second.ID {
		t.Fatalf("List order = %s, %s; want creation order", projects[0].ID, projects[1].ID)
	}
}

func TestNameExists(t *testing.T) {
	db := migratedTestDB(t)
	ctx := context.Background()
	exists, err := db.Projects().NameExists(ctx, "demo")
	if err != nil || exists {
		t.Fatalf("NameExists(empty library) = %v, %v", exists, err)
	}
	if err := db.Projects().Create(ctx, sampleProject(t, db.Clock(), "Demo")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	exists, err = db.Projects().NameExists(ctx, "DEMO")
	if err != nil || !exists {
		t.Fatalf("NameExists = %v, %v; want true", exists, err)
	}
}

func TestDeleteRemovesRow(t *testing.T) {
	db := migratedTestDB(t)
	ctx := context.Background()
	p := sampleProject(t, db.Clock(), "to-delete")
	if err := db.Projects().Create(ctx, p); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := db.Projects().Delete(ctx, p.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := db.Projects().Get(ctx, p.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("Get after Delete = %v, want CodeNotFound", err)
	}
}

func TestForeignKeysAreEnforced(t *testing.T) {
	db := migratedTestDB(t)
	_, err := db.writer.ExecContext(context.Background(),
		`INSERT INTO reference (id, project_id, kind, sha256, bytes, status, rights_json, created_at)
		 VALUES ('ref_1', 'prj_missing', 'video', 'abc', 1, 'registered', '{}', 1)`)
	if err == nil {
		t.Fatal("a reference with a dangling project_id was accepted")
	}
}

func TestTokensJSONShape(t *testing.T) {
	db := migratedTestDB(t)
	ctx := context.Background()
	p := sampleProject(t, db.Clock(), "tokens")
	if err := db.Projects().Create(ctx, p); err != nil {
		t.Fatalf("Create: %v", err)
	}
	var raw string
	if err := db.reader.QueryRowContext(ctx,
		`SELECT tokens_json FROM project WHERE id = ?`, p.ID.String()).Scan(&raw); err != nil {
		t.Fatalf("read tokens_json: %v", err)
	}
	for _, want := range []string{
		`"schema_version":1`,
		`"palette"`,
		`"accent":"#E4572E"`,
		`"scale":[96,64,40,28]`,
		`"cut_on_beat":true`,
	} {
		if !strings.Contains(raw, want) {
			t.Errorf("tokens_json lacks %s: %s", want, raw)
		}
	}
}

func TestBriefJSONStaysNull(t *testing.T) {
	db := migratedTestDB(t)
	ctx := context.Background()
	p := sampleProject(t, db.Clock(), "no-brief")
	if err := db.Projects().Create(ctx, p); err != nil {
		t.Fatalf("Create: %v", err)
	}
	var brief *string
	if err := db.reader.QueryRowContext(ctx,
		`SELECT brief_json FROM project WHERE id = ?`, p.ID.String()).Scan(&brief); err != nil {
		t.Fatalf("read brief_json: %v", err)
	}
	if brief != nil {
		t.Fatalf("brief_json = %q, want NULL until Phase 4", *brief)
	}
}

package domain

import (
	"errors"
	"strings"
	"testing"
)

func validProject() Project {
	return Project{
		ID:        NewProjectID(),
		Name:      "demo",
		Rate:      Rate{Num: 30, Den: 1},
		Width:     1920,
		Height:    1080,
		Tokens:    DefaultTheme(1920, 1080),
		Status:    StatusDraft,
		CreatedAt: 1_700_000_000_000,
		UpdatedAt: 1_700_000_000_000,
	}
}

func TestDefaultTheme(t *testing.T) {
	th := DefaultTheme(1920, 1080)

	if th.SchemaVersion != 1 {
		t.Fatalf("SchemaVersion = %d, want 1", th.SchemaVersion)
	}
	if th.Palette.BG != "#0B0B0C" || th.Palette.Ink != "#F4F1EA" || th.Palette.Accent != "#E4572E" {
		t.Fatalf("unexpected palette: %+v", th.Palette)
	}
	if len(th.Type.Scale) != 4 {
		t.Fatalf("type scale = %v, want four steps", th.Type.Scale)
	}
	if th.Motion.Character != "decisive" {
		t.Fatalf("motion character = %q, want %q", th.Motion.Character, "decisive")
	}
	if th.Grid.Cols != 12 {
		t.Fatalf("grid cols = %d, want 12", th.Grid.Cols)
	}
	if th.Grid.Margin < 24 || th.Grid.Margin%4 != 0 {
		t.Fatalf("margin = %d, want >=24 and a multiple of 4", th.Grid.Margin)
	}
	if err := th.Validate(); err != nil {
		t.Fatalf("DefaultTheme(1920,1080).Validate() = %v", err)
	}
	if hd, uhd := DefaultTheme(1920, 1080).Grid.Margin, DefaultTheme(3840, 2160).Grid.Margin; uhd <= hd {
		t.Fatalf("margin does not track size: hd=%d uhd=%d", hd, uhd)
	}
}

func TestThemeValidate(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*Theme)
		wantSub string
	}{
		{"schema version", func(th *Theme) { th.SchemaVersion = 2 }, "schema_version"},
		{"bg colour", func(th *Theme) { th.Palette.BG = "0B0B0C" }, "palette.bg"},
		{"ink colour", func(th *Theme) { th.Palette.Ink = "#F4F1E" }, "palette.ink"},
		{"accent colour", func(th *Theme) { th.Palette.Accent = "#E4572G" }, "palette.accent"},
		{"empty display face", func(th *Theme) { th.Type.Display = " " }, "type.display"},
		{"empty body face", func(th *Theme) { th.Type.Body = "" }, "type.body"},
		{"empty scale", func(th *Theme) { th.Type.Scale = nil }, "type.scale"},
		{"non-positive scale", func(th *Theme) { th.Type.Scale = []int{96, 0} }, "type.scale[1]"},
		{"grid cols", func(th *Theme) { th.Grid.Cols = 0 }, "grid.cols"},
		{"negative margin", func(th *Theme) { th.Grid.Margin = -4 }, "grid.margin"},
		{"negative gutter", func(th *Theme) { th.Grid.Gutter = -1 }, "grid.gutter"},
		{"empty motion character", func(th *Theme) { th.Motion.Character = "" }, "motion.character"},
		{"negative overlap", func(th *Theme) { th.Motion.MaxOverlapMS = -1 }, "max_overlap_ms"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			th := DefaultTheme(1920, 1080)
			tt.mutate(&th)
			err := th.Validate()
			if err == nil {
				t.Fatal("Validate() = nil, want error")
			}
			if !errors.Is(err, ErrValidation) {
				t.Fatalf("Validate() = %v, want ErrValidation", err)
			}
			if !strings.Contains(err.Error(), tt.wantSub) {
				t.Fatalf("Validate() = %q, want it to mention %q", err, tt.wantSub)
			}
		})
	}
}

func TestProjectValidate(t *testing.T) {
	if err := validProject().Validate(); err != nil {
		t.Fatalf("valid project: Validate() = %v", err)
	}
}

func TestProjectValidateRejects(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*Project)
		wantSub string
	}{
		{"missing id", func(p *Project) { p.ID = "" }, "project.id"},
		{"malformed id", func(p *Project) { p.ID = "prj_not-a-ulid" }, "project.id"},
		{"empty name", func(p *Project) { p.Name = "" }, "project.name"},
		{"long name", func(p *Project) { p.Name = strings.Repeat("a", 65) }, "project.name"},
		{"path separator", func(p *Project) { p.Name = "a/b" }, "path separators"},
		{"control character", func(p *Project) { p.Name = "a\x00b" }, "control characters"},
		{"invalid rate", func(p *Project) { p.Rate = Rate{30, 0} }, "project.fps"},
		{"odd width", func(p *Project) { p.Width = 1921 }, "project.width"},
		{"width too small", func(p *Project) { p.Width = 10 }, "project.width"},
		{"height too large", func(p *Project) { p.Height = 8000 }, "project.height"},
		{"unknown status", func(p *Project) { p.Status = "paused" }, "project.status"},
		{"lease without owner", func(p *Project) { until := Millis(1); p.LeaseUntil = &until }, "lease_owner"},
		{"invalid theme", func(p *Project) { p.Tokens.Palette.BG = "red" }, "palette.bg"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := validProject()
			tt.mutate(&p)
			err := p.Validate()
			if err == nil {
				t.Fatal("Validate() = nil, want error")
			}
			if !errors.Is(err, ErrValidation) {
				t.Fatalf("Validate() = %v, want ErrValidation", err)
			}
			if !strings.Contains(err.Error(), tt.wantSub) {
				t.Fatalf("Validate() = %q, want it to mention %q", err, tt.wantSub)
			}
		})
	}
}

func TestProjectValidateReportsAllProblems(t *testing.T) {
	p := validProject()
	p.Name = ""
	p.Width = 1921
	p.Status = "paused"

	err := p.Validate()
	if err == nil {
		t.Fatal("Validate() = nil, want joined error")
	}
	for _, want := range []string{"project.name", "project.width", "project.status"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("Validate() = %q, want it to mention %q", err, want)
		}
	}
}

func TestProjectStatusValid(t *testing.T) {
	for _, s := range []ProjectStatus{StatusDraft, StatusDirecting, StatusApproved, StatusProducing, StatusDone, StatusFailed} {
		if !s.Valid() {
			t.Fatalf("%q.Valid() = false", s)
		}
	}
	if ProjectStatus("").Valid() {
		t.Fatal(`"" isValid = true`)
	}
}

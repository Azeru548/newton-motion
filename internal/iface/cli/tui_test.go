package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"newton/internal/app"
	"newton/internal/domain"
)

func TestTUIShowsScreensAndQuits(t *testing.T) {
	home := t.TempDir()
	a := &appCLI{home: home, started: time.Now(), build: BuildInfo{Version: "test"}}
	resolved, err := a.loadConfig()
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	service, err := a.newService(resolved)
	if err != nil {
		t.Fatalf("newService: %v", err)
	}
	defer func() { _ = service.Close() }()
	const projectID = "prj_01ARZ3NDEKTSV4RRFFQ69G5FAV"
	if _, err := service.InitProject(context.Background(), app.InitRequest{Name: "demo", ProjectID: projectID, WorkDir: t.TempDir()}); err != nil {
		t.Fatalf("InitProject: %v", err)
	}
	var out bytes.Buffer
	input := "1\n2\n3\n4\nr\nq\n"
	if err := serveTUI(context.Background(), strings.NewReader(input), &out, service, projectID); err != nil {
		t.Fatalf("serveTUI: %v", err)
	}
	text := out.String()
	for _, want := range []string{"Newton TUI", "References (0)", "Storyboard revisions (0)", "Renders (0)", "Doctor", "project:"} {
		if !strings.Contains(text, want) {
			t.Fatalf("TUI output lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "unknown choice") {
		t.Fatalf("TUI rejected valid input:\n%s", text)
	}
}

func TestStoryboardDetailShowsApprovalDiff(t *testing.T) {
	prev := domain.Storyboard{Revision: 1, ContentHash: "aaaa", Graph: domain.SceneGraph{Scenes: []domain.Scene{
		{Intent: domain.BeatEstablish, DurationMS: 1000, Summary: "opening"},
	}}}
	next := domain.Storyboard{Revision: 2, ContentHash: "bbbb", Graph: domain.SceneGraph{Scenes: []domain.Scene{
		{Intent: domain.BeatEstablish, DurationMS: 1500, Summary: "opening"},
		{Intent: domain.BeatClose, DurationMS: 500, Summary: "end card"},
	}}}
	var out bytes.Buffer
	writeStoryboardDetail(&out, []domain.Storyboard{next, prev}, &next)
	text := out.String()
	for _, want := range []string{"Storyboard rev 2", "previous rev 1", "current  rev 2", "~ scene 1", "+ scene 2", "end card"} {
		if !strings.Contains(text, want) {
			t.Fatalf("detail output lacks %q:\n%s", want, text)
		}
	}
}

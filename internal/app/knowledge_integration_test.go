package app

import (
	"context"
	"os/exec"
	"path/filepath"
	"testing"

	"newton/internal/domain"
)

// TestKnowledgeIntegrationWithFFmpeg is a reproducible end-to-end check of the
// external-tool path: FFmpeg generates a deterministic three-shot clip, the
// Phase 1 pipeline measures it, and Phase 2 mines patterns and recipes from
// those measurements. It is skipped when the tools are absent; it makes no
// network calls.
func TestKnowledgeIntegrationWithFFmpeg(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test uses FFmpeg")
	}
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg is not installed")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe is not installed")
	}
	service, work := newTestService(t)
	project := mustProject(t, service, work)
	clip := filepath.Join(t.TempDir(), "shots.mp4")
	cmd := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "color=c=red:s=320x180:d=1:r=30",
		"-f", "lavfi", "-i", "color=c=blue:s=320x180:d=1:r=30",
		"-f", "lavfi", "-i", "color=c=green:s=320x180:d=1:r=30",
		"-filter_complex", "[0:v][1:v][2:v]concat=n=3:v=1:a=0,format=yuv420p[v]",
		"-map", "[v]", clip)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generate clip: %v\n%s", err, output)
	}
	ctx := context.Background()
	imported, err := service.ImportReference(ctx, ImportRequest{
		Path: clip, ProjectRef: project.ID.String(), Rights: domain.Rights{License: "generated"},
	})
	if err != nil {
		t.Fatalf("ImportReference: %v", err)
	}
	if imported.Segments < 2 {
		t.Fatalf("detected %d shots in a three-shot clip", imported.Segments)
	}
	result, err := service.ExtractKnowledge(ctx, KnowledgeExtractionRequest{
		ReferenceID: imported.Reference.ID.String(),
	})
	if err != nil {
		t.Fatalf("ExtractKnowledge: %v", err)
	}
	if result.Patterns == 0 {
		t.Fatalf("real footage produced no patterns: %+v", result)
	}
	patterns, err := service.ListPatterns(ctx, KnowledgeFilter{ReferenceID: imported.Reference.ID.String()})
	if err != nil {
		t.Fatalf("ListPatterns: %v", err)
	}
	for _, pattern := range patterns {
		if pattern.Citation == "" || len(pattern.Evidence) == 0 {
			t.Fatalf("pattern lost provenance: %+v", pattern)
		}
	}
}

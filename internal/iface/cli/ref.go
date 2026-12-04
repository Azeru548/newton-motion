package cli

import (
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"newton/internal/app"
	"newton/internal/config"
	"newton/internal/domain"
)

// referenceView is the stable JSON shape of a reference row.
type referenceView struct {
	ID          string `json:"id"`
	ProjectID   string `json:"project_id,omitempty"`
	Kind        string `json:"kind"`
	Source      string `json:"source,omitempty"`
	SHA256      string `json:"sha256"`
	Bytes       int64  `json:"bytes"`
	Status      string `json:"status"`
	DurationMS  int64  `json:"duration_ms"`
	FPS         string `json:"fps,omitempty"`
	Width       int    `json:"width,omitempty"`
	Height      int    `json:"height,omitempty"`
	Rotation    int    `json:"rotation,omitempty"`
	VFR         bool   `json:"variable_frame_rate,omitempty"`
	License     string `json:"license,omitempty"`
	Attribution string `json:"attribution,omitempty"`
	SourceURL   string `json:"source_url,omitempty"`
	CreatedAt   int64  `json:"created_at"`
}

type segmentView struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`
	ParentID   string `json:"parent_id,omitempty"`
	Ordinal    int    `json:"ordinal"`
	StartMS    int64  `json:"start_ms"`
	EndMS      int64  `json:"end_ms"`
	DurationMS int64  `json:"duration_ms"`
	Citation   string `json:"citation"`
}

type keyframeView struct {
	SegmentID string `json:"segment_id"`
	Index     int    `json:"index"`
	TimeMS    int64  `json:"time_ms"`
	SHA256    string `json:"sha256"`
	Bytes     int64  `json:"bytes"`
	Width     int    `json:"width,omitempty"`
	Height    int    `json:"height,omitempty"`
	Path      string `json:"path,omitempty"`
}

type referenceDetailView struct {
	referenceView
	Segments   []segmentView             `json:"segments"`
	Scenes     []domain.SceneAnalysis    `json:"scenes"`
	Transcript *domain.TranscriptPayload `json:"transcript,omitempty"`
	Stages     []app.StageStatus         `json:"stages"`
	Keyframes  []keyframeView            `json:"keyframes"`
}

type importView struct {
	Reference referenceView     `json:"reference"`
	Created   bool              `json:"created"`
	Segments  int               `json:"segments"`
	Keyframes int               `json:"keyframes"`
	Stages    []app.StageStatus `json:"stages"`
	Degraded  bool              `json:"degraded"`
}

func toReferenceView(ref domain.Reference) referenceView {
	return referenceView{
		ID: ref.ID.String(), ProjectID: ref.ProjectID.String(), Kind: string(ref.Kind),
		Source: ref.SourceURI, SHA256: ref.SHA256, Bytes: ref.Bytes,
		Status: string(ref.Status), DurationMS: int64(ref.Media.Duration),
		FPS: rateString(ref.Media), Width: ref.Media.DisplayWidth(),
		Height: ref.Media.DisplayHeight(), Rotation: ref.Media.Rotation,
		VFR:     ref.Media.VariableFrameRate,
		License: ref.Rights.License, Attribution: ref.Rights.Attribution,
		SourceURL: ref.Rights.SourceURL, CreatedAt: int64(ref.CreatedAt),
	}
}

func rateString(m domain.MediaInfo) string {
	if m.Rate.Num == 0 || m.Rate.Den == 0 {
		return ""
	}
	return m.Rate.String()
}

func toImportView(result app.ImportResult) importView {
	return importView{
		Reference: toReferenceView(result.Reference), Created: result.Created,
		Segments: result.Segments, Keyframes: result.Keyframes,
		Stages: result.Stages, Degraded: result.Degraded,
	}
}

func (a *appCLI) newRefCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "ref",
		Short: "Import, list and inspect reference videos",
		Args:  cobra.NoArgs,
		RunE:  func(cmd *cobra.Command, args []string) error { return cmd.Help() },
	}
	cmd.AddCommand(a.newRefAddCmd())
	cmd.AddCommand(a.newRefListCmd())
	cmd.AddCommand(a.newRefShowCmd())
	cmd.AddCommand(a.newRefRmCmd())
	return cmd
}

func (a *appCLI) newRefAddCmd() *cobra.Command {
	var license, attribution, sourceURL, level string
	var reanalyze, noSpeech bool
	cmd := &cobra.Command{
		Use:   "add <path>",
		Short: "Import a reference video and analyse it",
		Long: `Import a video into the project's reference library.

The source bytes are hashed before anything is written, so importing the same
file twice is a no-op that returns the existing reference. Deterministic facts
(shots, motion, palette, composition, text, loudness) are measured in Go;
transcription is optional and only runs when [asr] is configured.

--license is required in spirit: a reference without provenance is not
defensible, so an omitted value is recorded as "unspecified".`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			resolved, err := a.loadConfig()
			if err != nil {
				return err
			}
			service, err := a.newService(resolved)
			if err != nil {
				return err
			}
			defer func() { _ = service.Close() }()

			result, err := service.ImportReference(cmd.Context(), app.ImportRequest{
				Path:       args[0],
				ProjectRef: a.projectRef(resolved),
				Rights: domain.Rights{
					License: license, Attribution: attribution, SourceURL: sourceURL,
				},
				Reanalyze: reanalyze,
				Level:     analysisLevel(level),
				NoSpeech:  noSpeech,
			})
			if err != nil {
				return err
			}
			data := toImportView(result)
			a.emitSuccess(data, func(w io.Writer) {
				if data.Created {
					fmt.Fprintf(w, "reference %s imported: %d shots, %d keyframes (%s)\n",
						data.Reference.ID, data.Segments, data.Keyframes, data.Reference.Status)
				} else {
					fmt.Fprintf(w, "reference %s already registered (%d shots)\n",
						data.Reference.ID, data.Segments)
				}
				writeStages(w, data.Stages)
			})
			return nil
		},
	}
	cmd.Flags().StringVar(&license, "license", "", "rights: licence or provenance statement (default \"unspecified\")")
	cmd.Flags().StringVar(&attribution, "attribution", "", "rights: attribution line")
	cmd.Flags().StringVar(&sourceURL, "source", "", "rights: where the material came from")
	cmd.Flags().BoolVar(&reanalyze, "reanalyze", false, "re-run analysis for an already-imported source")
	cmd.Flags().BoolVar(&noSpeech, "no-speech", false, "skip transcription even when [asr] is configured")
	cmd.Flags().StringVar(&level, "level", "", "analysis level: structural, standard or deep")
	return cmd
}

func (a *appCLI) newRefListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List the project's references",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			resolved, err := a.loadConfig()
			if err != nil {
				return err
			}
			service, err := a.newService(resolved)
			if err != nil {
				return err
			}
			defer func() { _ = service.Close() }()

			refs, err := service.ListReferences(cmd.Context(), a.projectRef(resolved))
			if err != nil {
				return err
			}
			views := make([]referenceView, len(refs))
			for i, ref := range refs {
				views[i] = toReferenceView(ref)
			}
			a.emitSuccess(views, func(w io.Writer) {
				if len(views) == 0 {
					fmt.Fprintln(w, "no references yet; import one with newton ref add <path>")
					return
				}
				for _, view := range views {
					fmt.Fprintf(w, "%s  %-9s %-10s %s  %s\n",
						view.ID, view.Status, domain.Millis(view.DurationMS),
						view.FPS+"fps", filepath.Base(view.Source))
				}
			})
			return nil
		},
	}
}

func (a *appCLI) newRefShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "show <id>",
		Short: "Show one reference's analysis",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			resolved, err := a.loadConfig()
			if err != nil {
				return err
			}
			service, err := a.newService(resolved)
			if err != nil {
				return err
			}
			defer func() { _ = service.Close() }()

			detail, err := service.GetReference(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			view := referenceDetailView{
				referenceView: toReferenceView(detail.Reference),
				Scenes:        detail.Scenes,
				Transcript:    detail.Transcript,
				Stages:        detail.Stages,
			}
			for _, segment := range detail.Segments {
				view.Segments = append(view.Segments, segmentView{
					ID: segment.ID, Kind: string(segment.Kind), ParentID: segment.ParentID,
					Ordinal: segment.Ordinal, StartMS: int64(segment.Range.Start),
					EndMS: int64(segment.Range.End), DurationMS: int64(segment.Duration()),
					Citation: segment.Citation(),
				})
			}
			for _, frame := range detail.Keyframes {
				hex := frame.SHA256
				path := ""
				if len(hex) >= 4 {
					path = filepath.Join(service.Paths().Blobs, hex[0:2], hex[2:4], hex)
				}
				view.Keyframes = append(view.Keyframes, keyframeView{
					SegmentID: frame.SegmentID, Index: frame.Index, TimeMS: int64(frame.Time),
					SHA256: frame.SHA256, Bytes: frame.Bytes, Width: frame.Width,
					Height: frame.Height, Path: path,
				})
			}
			a.emitSuccess(view, func(w io.Writer) {
				fmt.Fprintf(w, "reference %s  %s  %s\n", view.ID, view.Status, view.Source)
				fmt.Fprintf(w, "  %s  %s  %d shots  %d keyframes\n",
					domain.Millis(view.DurationMS), view.FPS+"fps", len(detail.Scenes), len(view.Keyframes))
				writeStages(w, view.Stages)
				if view.Transcript != nil && view.Transcript.Text != "" {
					fmt.Fprintf(w, "  transcript: %s\n", truncate(view.Transcript.Text, 120))
				}
				for _, scene := range view.Scenes {
					fmt.Fprintf(w, "  #%02d %s-%s  %s\n", scene.Ordinal,
						domain.Millis(scene.Range.Start), domain.Millis(scene.Range.End), scene.Summary())
				}
			})
			return nil
		},
	}
}

func (a *appCLI) newRefRmCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "rm <id>",
		Short: "Remove a reference and its derived analysis",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			resolved, err := a.loadConfig()
			if err != nil {
				return err
			}
			service, err := a.newService(resolved)
			if err != nil {
				return err
			}
			defer func() { _ = service.Close() }()

			if err := service.DeleteReference(cmd.Context(), args[0]); err != nil {
				return err
			}
			data := struct {
				ID      string `json:"id"`
				Deleted bool   `json:"deleted"`
			}{ID: args[0], Deleted: true}
			a.emitSuccess(data, func(w io.Writer) {
				fmt.Fprintf(w, "reference %s removed\n", data.ID)
			})
			return nil
		},
	}
}

func (a *appCLI) newAnalyzeCmd() *cobra.Command {
	var stage, level string
	var noSpeech bool
	cmd := &cobra.Command{
		Use:   "analyze <id>",
		Short: "Re-run analysis for a reference, or repair one stage",
		Long: `Re-run the pipeline for a reference.

With --stage, only one stage is repaired:
  speech  re-transcribe and fold the transcript into the stored scenes
  index   rebuild this reference's vectors from stored scene observations

A full re-run keeps the reference id, so segment ids and citations stay stable.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			resolved, err := a.loadConfig()
			if err != nil {
				return err
			}
			service, err := a.newService(resolved)
			if err != nil {
				return err
			}
			defer func() { _ = service.Close() }()

			result, err := service.AnalyzeReference(cmd.Context(), args[0], app.AnalyzeOptions{
				Stage: stage, Level: analysisLevel(level), NoSpeech: noSpeech,
			})
			if err != nil {
				return err
			}
			data := toImportView(result)
			a.emitSuccess(data, func(w io.Writer) {
				fmt.Fprintf(w, "reference %s analysed: %d shots (%s)\n",
					data.Reference.ID, data.Segments, data.Reference.Status)
				writeStages(w, data.Stages)
			})
			return nil
		},
	}
	cmd.Flags().StringVar(&stage, "stage", "", "repair one stage: speech or index")
	cmd.Flags().StringVar(&level, "level", "", "analysis level: structural, standard or deep")
	cmd.Flags().BoolVar(&noSpeech, "no-speech", false, "skip transcription even when [asr] is configured")
	return cmd
}

func writeStages(w io.Writer, stages []app.StageStatus) {
	for _, stage := range stages {
		line := fmt.Sprintf("  %-10s %s", stage.Stage, stage.State)
		if stage.DurationMS > 0 {
			line += fmt.Sprintf(" (%dms)", stage.DurationMS)
		}
		if stage.Detail != "" {
			line += "  " + stage.Detail
		}
		fmt.Fprintln(w, line)
	}
}

func analysisLevel(raw string) config.AnalysisLevel {
	return config.AnalysisLevel(strings.TrimSpace(raw))
}

func truncate(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n]) + "…"
}

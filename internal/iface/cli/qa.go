package cli

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"newton/internal/app"
	"newton/internal/domain"
)

func (a *appCLI) newQACmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "qa",
		Short: "Run and inspect deterministic visual QA",
		Args:  cobra.NoArgs,
		RunE:  func(cmd *cobra.Command, args []string) error { return cmd.Help() },
	}
	cmd.AddCommand(a.newQARunCmd())
	cmd.AddCommand(a.newQAShowCmd())
	cmd.AddCommand(a.newQAHistoryCmd())
	return cmd
}

func (a *appCLI) newQARunCmd() *cobra.Command {
	var (
		renderID string
		profile  string
		samples  int
		sheet    string
		force    bool
	)
	cmd := &cobra.Command{
		Use:   "run",
		Short: "Run deterministic checks against a rendered video",
		Long: `Extract representative lossless frames, build a contact sheet, probe the
container and evaluate every deterministic check. The report binds the exact
render digest and storyboard hash; results never claim subjective taste.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			resolved, err := a.loadConfig()
			if err != nil {
				return err
			}
			qaProfile := domain.QAProfile(strings.TrimSpace(profile))
			if qaProfile != "" && !qaProfile.Valid() {
				return domain.E(domain.CodeValidation, "unknown qa profile %q", profile).
					WithHint("profiles are standard, strict, relaxed or custom")
			}
			service, err := a.newService(resolved)
			if err != nil {
				return err
			}
			defer func() { _ = service.Close() }()
			report, err := service.RunQA(cmd.Context(), a.projectRef(resolved), app.QARunOptions{
				RenderID: renderID, Profile: qaProfile, Samples: samples,
			})
			if err != nil {
				return err
			}
			exported := ""
			if sheet != "" {
				if err := service.ExportQAContactSheet(cmd.Context(), a.projectRef(resolved),
					report.ID.String(), sheet, force); err != nil {
					return err
				}
				exported = sheet
			}
			payload := struct {
				domain.QAReport
				ContactSheetPath string `json:"contact_sheet_path,omitempty"`
			}{report, exported}
			a.emitSuccess(payload, func(w io.Writer) {
				printQAReport(w, report)
				if exported != "" {
					fmt.Fprintf(w, "  contact sheet: %s\n", exported)
				}
			})
			if report.Status == domain.QAFailed {
				return domain.E(domain.CodeValidation, "qa failed with %d finding(s)", len(report.Findings)).
					WithHint("inspect findings, then apply a typed refinement")
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&renderID, "render", "", "render id (default: latest successful)")
	cmd.Flags().StringVar(&profile, "profile", "", "quality profile: standard, strict, relaxed or custom")
	cmd.Flags().IntVar(&samples, "samples", 0, "representative frames (4-48; default deterministic)")
	cmd.Flags().StringVar(&sheet, "contact-sheet", "", "also write the contact sheet PNG to this path")
	cmd.Flags().BoolVar(&force, "force", false, "overwrite --contact-sheet")
	return cmd
}

func (a *appCLI) newQAShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "show [report-id]",
		Short: "Show one QA report and whether it is stale",
		Args:  cobra.MaximumNArgs(1),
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
			id := ""
			if len(args) == 1 {
				id = args[0]
			}
			result, err := service.ShowQA(cmd.Context(), a.projectRef(resolved), id)
			if err != nil {
				return err
			}
			a.emitSuccess(result, func(w io.Writer) {
				printQAReport(w, result.Report)
				if result.Stale {
					fmt.Fprintf(w, "  stale: %s\n", result.Reason)
				}
			})
			return nil
		},
	}
}

func (a *appCLI) newQAHistoryCmd() *cobra.Command {
	var limit int
	cmd := &cobra.Command{
		Use:   "history",
		Short: "List QA reports, newest first",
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
			reports, err := service.QAHistory(cmd.Context(), a.projectRef(resolved), limit)
			if err != nil {
				return err
			}
			a.emitSuccess(reports, func(w io.Writer) {
				if len(reports) == 0 {
					fmt.Fprintln(w, "no qa reports")
					return
				}
				for _, report := range reports {
					fmt.Fprintf(w, "%s  %-11s %-8s %s  %d finding(s)\n",
						report.ID, report.Status, report.Profile, report.CreatedAt, len(report.Findings))
				}
			})
			return nil
		},
	}
	cmd.Flags().IntVar(&limit, "limit", 50, "maximum rows")
	return cmd
}

func (a *appCLI) newRefineCmd() *cobra.Command {
	var (
		reportID  string
		patchPath string
		rationale string
		actor     string
		render    bool
		codec     string
		format    string
		preset    string
		size      string
		crf       int
		bitrate   int
	)
	cmd := &cobra.Command{
		Use:   "refine",
		Short: "Apply a bounded typed patch to a QA report's storyboard",
		Long: `Load a JSON refinement patch whose operations can only change timing,
position, typography, motion parameters, transitions or asset selection. Each
operation is validated against the SceneGraph schema before a new immutable
revision is saved.

Patches that change text content, asset selection or transitions invalidate
approval and need a human. Other patches preserve approval with a hash-bound
system approval. --render re-renders the new revision and immediately re-runs QA.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			resolved, err := a.loadConfig()
			if err != nil {
				return err
			}
			if strings.TrimSpace(reportID) == "" || strings.TrimSpace(patchPath) == "" {
				return domain.E(domain.CodeValidation, "refine requires --report and --patch")
			}
			var raw []byte
			if patchPath == "-" {
				raw, err = io.ReadAll(cmd.InOrStdin())
			} else {
				raw, err = os.ReadFile(patchPath)
			}
			if err != nil {
				return domain.E(domain.CodeValidation, "read patch %s: %v", patchPath, err)
			}
			width, height, err := parseFrameSize(size)
			if err != nil {
				return err
			}
			service, err := a.newService(resolved)
			if err != nil {
				return err
			}
			defer func() { _ = service.Close() }()
			result, err := service.Refine(cmd.Context(), a.projectRef(resolved), app.RefineOptions{
				QAReportID: reportID, Patch: raw, Rationale: rationale, Actor: actor,
				Render: render,
				RenderOptions: app.RenderOptions{
					Codec: codec, Format: format, Preset: preset,
					Width: width, Height: height, CRF: crf, BitrateKbps: bitrate,
				},
			})
			if err != nil {
				return err
			}
			a.emitSuccess(result, func(w io.Writer) {
				applied := result.Refinement
				fmt.Fprintf(w, "%s  storyboard %s rev %d  %s\n", applied.Patch.ID,
					applied.Storyboard.ID, applied.Storyboard.Revision,
					map[bool]string{true: "structural (re-approval required)", false: "approval preserved"}[applied.Structural])
				fmt.Fprintf(w, "  scenes: %s  operations: %d\n",
					strings.Join(applied.AffectedScenes, ", "), len(applied.Patch.Operations))
				if result.Render != nil {
					printRender(w, result.Render.Render)
				}
				if result.QA != nil {
					printQAReport(w, *result.QA)
				}
			})
			return nil
		},
	}
	cmd.Flags().StringVar(&reportID, "report", "", "qa report id")
	cmd.Flags().StringVar(&patchPath, "patch", "", "typed JSON patch path, or - for stdin")
	cmd.Flags().StringVar(&rationale, "rationale", "", "why this patch was chosen")
	cmd.Flags().StringVar(&actor, "actor", "", "approval actor (default: agent:qa-refinement)")
	cmd.Flags().BoolVar(&render, "render", false, "re-render the new revision and re-run qa")
	cmd.Flags().StringVar(&codec, "codec", "", "video codec for --render")
	cmd.Flags().StringVar(&format, "format", "", "container for --render")
	cmd.Flags().StringVar(&preset, "preset", "", "encoder preset for --render")
	cmd.Flags().StringVar(&size, "size", "", "frame size WxH for --render")
	cmd.Flags().IntVar(&crf, "crf", 0, "constant quality for --render")
	cmd.Flags().IntVar(&bitrate, "bitrate", 0, "target bitrate for --render")
	return cmd
}

func (a *appCLI) newProductionValidateCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "validate [render-id]",
		Short: "Gate the current render on a passing, non-stale QA report",
		Args:  cobra.MaximumNArgs(1),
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
			id := ""
			if len(args) == 1 {
				id = args[0]
			}
			result, err := service.ValidateProduction(cmd.Context(), a.projectRef(resolved), id)
			if err != nil {
				// The gate decision is persisted even when it rejects, so a
				// caller asking for JSON still receives the auditable record.
				if result.ID != "" {
					a.emitSuccess(result, func(w io.Writer) {
						fmt.Fprintf(w, "%s  valid=%t  render %s\n  %s\n",
							result.ID, result.Valid, result.RenderID, result.Reason)
					})
				}
				return err
			}
			a.emitSuccess(result, func(w io.Writer) {
				fmt.Fprintf(w, "%s  valid=%t  render %s\n", result.ID, result.Valid, result.RenderID)
			})
			return nil
		},
	}
}

func printQAReport(w io.Writer, report domain.QAReport) {
	fmt.Fprintf(w, "%s  %s  %s  %s\n", report.ID, report.Status, report.Profile, report.CreatedAt)
	fmt.Fprintf(w, "  render %s  storyboard %s  %s\n",
		report.RenderID, report.StoryboardID, abbrevHash(report.StoryboardHash))
	if report.Status == domain.QAPending {
		fmt.Fprintln(w, "  checks have not completed")
		return
	}
	fmt.Fprintf(w, "  checks: %d  findings: %d", len(report.Checks), len(report.Findings))
	if worst := report.WorstSeverity(); worst != "" {
		fmt.Fprintf(w, "  worst: %s", worst)
	}
	fmt.Fprintln(w)
	for _, finding := range report.Findings {
		location := string(finding.Check)
		if finding.TimeMS > 0 {
			location += " @ " + finding.TimeMS.String()
		}
		fmt.Fprintf(w, "  %-8s %-28s %s  %s\n",
			finding.Severity, finding.Code, location, finding.Message)
	}
	if report.ContactSheet != nil {
		fmt.Fprintf(w, "  contact sheet: %dx%d  %d frames  %s\n",
			report.ContactSheet.Width, report.ContactSheet.Height,
			report.ContactSheet.Frames, abbrevHash(report.ContactSheet.SHA256))
	}
}

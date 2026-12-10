package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"newton/internal/app"
	"newton/internal/domain"
)

func (a *appCLI) newBriefCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "brief",
		Short: "Create and inspect the project's creative brief",
		Args:  cobra.NoArgs,
		RunE:  func(cmd *cobra.Command, args []string) error { return cmd.Help() },
	}
	cmd.AddCommand(a.newBriefSetCmd())
	cmd.AddCommand(a.newBriefShowCmd())
	return cmd
}

func (a *appCLI) newBriefSetCmd() *cobra.Command {
	var (
		file        string
		product     string
		audience    string
		objective   string
		keyMessage  string
		duration    float64
		format      string
		visual      []string
		constraints []string
		assets      []string
	)
	cmd := &cobra.Command{
		Use:   "set",
		Short: "Validate and store a creative brief",
		Long: `Store the project brief from flags or a JSON document.

JSON input (--file path, or - for stdin) uses the domain shape:
  product, audience, objective, key_message, duration_ms, format,
  visual_preferences, constraints, assets.

Flags are the human/script form; they are mutually exclusive with --file so a
half-merged document cannot silently replace a field.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			resolved, err := a.loadConfig()
			if err != nil {
				return err
			}
			var brief domain.CreativeBrief
			if file != "" {
				for _, name := range []string{"product", "audience", "objective", "key-message", "duration", "format", "visual", "constraint", "asset"} {
					if cmd.Flags().Changed(name) {
						return domain.E(domain.CodeValidation, "--file cannot be combined with --%s", name).
							WithHint("put every field in the JSON document or use flags without --file")
					}
				}
				raw, err := readSmallFile(file, 1<<20)
				if err != nil {
					return err
				}
				dec := json.NewDecoder(bytes.NewReader(raw))
				dec.DisallowUnknownFields()
				if err := dec.Decode(&brief); err != nil {
					return domain.E(domain.CodeValidation, "invalid brief JSON: %v", err).WithCause(err)
				}
				if err := ensureEOF(dec); err != nil {
					return err
				}
			} else {
				parsed, err := parseBriefAssets(assets)
				if err != nil {
					return err
				}
				brief = domain.CreativeBrief{
					SchemaVersion: domain.BriefSchemaVersion,
					Product:       product, Audience: audience, Objective: objective,
					KeyMessage: keyMessage, DurationMS: secondsToMS(duration),
					Format: domain.Aspect(format), VisualPreferences: visual,
					Constraints: constraints, Assets: parsed,
				}
			}
			service, err := a.newService(resolved)
			if err != nil {
				return err
			}
			defer func() { _ = service.Close() }()
			result, err := service.SetBrief(cmd.Context(), a.projectRef(resolved), brief)
			if err != nil {
				return err
			}
			a.emitSuccess(result, func(w io.Writer) {
				fmt.Fprintf(w, "brief stored for project %s  %s  %s  %s\n",
					result.ProjectID, domain.Millis(brief.DurationMS), brief.Format, result.BriefHash[:12])
				fmt.Fprintf(w, "  %s\n  audience: %s\n  message: %s\n", brief.Product, brief.Audience, brief.KeyMessage)
			})
			return nil
		},
	}
	cmd.Flags().StringVar(&file, "file", "", "read the brief from JSON (path, or - for stdin)")
	cmd.Flags().StringVar(&product, "product", "", "product name")
	cmd.Flags().StringVar(&audience, "audience", "", "target audience")
	cmd.Flags().StringVar(&objective, "objective", "", "campaign objective")
	cmd.Flags().StringVar(&keyMessage, "key-message", "", "single key message")
	cmd.Flags().Float64Var(&duration, "duration", 30, "total duration in seconds")
	cmd.Flags().StringVar(&format, "format", string(domain.Aspect16x9), "output format: 16:9, 9:16 or 1:1")
	cmd.Flags().StringSliceVar(&visual, "visual", nil, "visual preference (repeatable)")
	cmd.Flags().StringSliceVar(&constraints, "constraint", nil, "constraint (repeatable)")
	cmd.Flags().StringSliceVar(&assets, "asset", nil, "declared asset, id=kind:label (repeatable)")
	return cmd
}

func (a *appCLI) newBriefShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "show",
		Short: "Show the stored creative brief",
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
			result, err := service.GetBrief(cmd.Context(), a.projectRef(resolved))
			if err != nil {
				return err
			}
			a.emitSuccess(result, func(w io.Writer) {
				brief := result.Brief
				fmt.Fprintf(w, "%s  %s  %s  %s\n", brief.Product, domain.Millis(brief.DurationMS), brief.Format, result.BriefHash[:12])
				fmt.Fprintf(w, "  audience: %s\n  objective: %s\n  message: %s\n", brief.Audience, brief.Objective, brief.KeyMessage)
				if len(brief.VisualPreferences) > 0 {
					fmt.Fprintf(w, "  visual: %s\n", strings.Join(brief.VisualPreferences, ", "))
				}
				for _, constraint := range brief.Constraints {
					fmt.Fprintf(w, "  constraint: %s\n", constraint)
				}
			})
			return nil
		},
	}
}

func (a *appCLI) newDirectCmd() *cobra.Command {
	var showID string
	var latest bool
	cmd := &cobra.Command{
		Use:   "direct",
		Short: "Generate a cited creative direction from the brief and motion library",
		Long: `Generate one structured creative direction.

The planner receives the brief, stored recipes, primitive catalogue and
reference patterns. Its decision citations are resolved back to those supplied
ids; anything invented is rejected and retried within a bounded budget. There
is no deterministic substitute when the configured planner cannot produce a
valid direction.`,
		Args: cobra.NoArgs,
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
			var direction domain.CreativeDirection
			switch {
			case showID != "" && latest:
				return domain.E(domain.CodeValidation, "--direction and --latest are mutually exclusive")
			case showID != "":
				direction, err = service.GetDirection(cmd.Context(), showID)
			case latest:
				direction, err = service.LatestDirection(cmd.Context(), a.projectRef(resolved))
			default:
				direction, err = service.GenerateDirection(cmd.Context(), a.projectRef(resolved))
			}
			if err != nil {
				return err
			}
			a.emitSuccess(direction, func(w io.Writer) {
				printDirection(w, direction)
			})
			return nil
		},
	}
	cmd.Flags().StringVar(&showID, "direction", "", "show this direction instead of generating one")
	cmd.Flags().BoolVar(&latest, "latest", false, "show the latest direction instead of generating one")
	return cmd
}

func printDirection(w io.Writer, direction domain.CreativeDirection) {
	fmt.Fprintf(w, "%s  %s  %s\n", direction.ID, direction.Name, shortDigest(direction.ContentHash))
	fmt.Fprintf(w, "  %s\n", direction.Thesis)
	fmt.Fprintf(w, "  visual: %s\n", strings.Join(direction.VisualLanguage, ", "))
	fmt.Fprintf(w, "  pacing: %s, %.1f cuts/10s, cut_on_beat=%t\n",
		direction.Pacing.Character, direction.Pacing.CutsPerTenSeconds, direction.Pacing.CutOnBeat)
	fmt.Fprintf(w, "  typography: %s\n  composition: %s\n", direction.Typography.Strategy, direction.Composition.Strategy)
	for _, beat := range direction.Narrative {
		fmt.Fprintf(w, "  beat %-10s %4.0f%%  %s\n", beat.Intent, beat.Share*100, beat.Summary)
	}
	for _, decision := range direction.Decisions {
		fmt.Fprintf(w, "  %-16s %s (%d evidence)\n", decision.Area, decision.Choice, len(decision.Evidence))
	}
}

func (a *appCLI) newStoryboardCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "storyboard",
		Short: "Generate, inspect and approve storyboard revisions",
		Args:  cobra.NoArgs,
		RunE:  func(cmd *cobra.Command, args []string) error { return cmd.Help() },
	}
	cmd.AddCommand(a.newStoryboardGenerateCmd())
	cmd.AddCommand(a.newStoryboardShowCmd())
	cmd.AddCommand(a.newStoryboardVersionsCmd())
	cmd.AddCommand(a.newStoryboardDecisionCmd(true))
	cmd.AddCommand(a.newStoryboardDecisionCmd(false))
	return cmd
}

func (a *appCLI) newStoryboardGenerateCmd() *cobra.Command {
	var directionID string
	cmd := &cobra.Command{
		Use:   "generate",
		Short: "Generate a validated SceneGraph revision from a direction",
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
			result, err := service.GenerateStoryboard(cmd.Context(), a.projectRef(resolved), directionID)
			if err != nil {
				return err
			}
			a.emitSuccess(result, func(w io.Writer) {
				printStoryboard(w, result.Storyboard)
				fmt.Fprintf(w, "  generated in %d attempt(s)\n", result.Attempts)
			})
			return nil
		},
	}
	cmd.Flags().StringVar(&directionID, "direction", "", "direction id (default: latest)")
	return cmd
}

func (a *appCLI) newStoryboardShowCmd() *cobra.Command {
	var revision int
	cmd := &cobra.Command{
		Use:   "show [storyboard-id]",
		Short: "Inspect the current or a specific storyboard revision",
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
			var storyboard domain.Storyboard
			if len(args) == 1 {
				if revision != 0 {
					return domain.E(domain.CodeValidation, "pass a storyboard id or --revision, not both")
				}
				storyboard, err = service.GetStoryboard(cmd.Context(), args[0])
			} else {
				storyboard, err = service.StoryboardRevision(cmd.Context(), a.projectRef(resolved), revision)
			}
			if err != nil {
				return err
			}
			a.emitSuccess(storyboard, func(w io.Writer) { printStoryboard(w, storyboard) })
			return nil
		},
	}
	cmd.Flags().IntVar(&revision, "revision", 0, "revision number (default: current)")
	return cmd
}

func printStoryboard(w io.Writer, storyboard domain.Storyboard) {
	fmt.Fprintf(w, "revision %d  %s  %s  %s  %s\n", storyboard.Revision, storyboard.ID,
		storyboard.Status, domain.Millis(storyboard.Graph.TotalDuration()), shortDigest(storyboard.ContentHash))
	fmt.Fprintf(w, "  direction %s  generator %s\n", storyboard.DirectionID, storyboard.Generator)
	for i, scene := range storyboard.Graph.Scenes {
		fmt.Fprintf(w, "  %d. %-10s %6s  %s  (%d layers, %d motion, %d recipes)\n",
			i+1, scene.Intent, domain.Millis(scene.DurationMS), scene.Summary,
			len(scene.Layers), len(scene.Motion), len(scene.Recipes))
	}
	for _, transition := range storyboard.Graph.Transitions {
		fmt.Fprintf(w, "  transition %s -> %s  %s %dms\n", transition.FromSceneID,
			transition.ToSceneID, transition.Kind, transition.DurationMS)
	}
}

func (a *appCLI) newStoryboardVersionsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "versions",
		Short: "List every storyboard revision and content hash",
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
			versions, err := service.StoryboardVersions(cmd.Context(), a.projectRef(resolved))
			if err != nil {
				return err
			}
			a.emitSuccess(versions, func(w io.Writer) {
				for _, storyboard := range versions {
					fmt.Fprintf(w, "r%d  %s  %-10s  %s  %s\n", storyboard.Revision, storyboard.ID,
						storyboard.Status, shortDigest(storyboard.ContentHash), domain.Millis(storyboard.CreatedAt))
				}
			})
			return nil
		},
	}
}

func (a *appCLI) newStoryboardDecisionCmd(approve bool) *cobra.Command {
	var (
		id       string
		revision int
		actor    string
		notes    string
	)
	verb := "approve"
	if !approve {
		verb = "reject"
	}
	cmd := &cobra.Command{
		Use:   verb,
		Short: strings.ToUpper(verb[:1]) + verb[1:] + " the current storyboard revision by its exact content hash",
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
			req := app.ApprovalRequest{
				ProjectRef: a.projectRef(resolved), StoryboardID: id,
				Revision: revision, Actor: actor, Notes: notes,
			}
			var result app.ApprovalResult
			if approve {
				result, err = service.ApproveStoryboard(cmd.Context(), req)
			} else {
				result, err = service.RejectStoryboard(cmd.Context(), req)
			}
			if err != nil {
				return err
			}
			a.emitSuccess(result, func(w io.Writer) {
				fmt.Fprintf(w, "revision %d %s by %s  hash %s\n", result.Storyboard.Revision,
					result.Approval.Decision, result.Approval.Actor, shortDigest(result.Approval.ContentHash))
			})
			return nil
		},
	}
	cmd.Flags().StringVar(&id, "id", "", "storyboard revision id (default: current)")
	cmd.Flags().IntVar(&revision, "revision", 0, "revision number (default: current)")
	cmd.Flags().StringVar(&actor, "actor", "", "decision actor, e.g. human:alex or agent:buffy")
	cmd.Flags().StringVar(&notes, "notes", "", "decision notes")
	_ = cmd.MarkFlagRequired("actor")
	return cmd
}

func readSmallFile(path string, limit int64) ([]byte, error) {
	var reader io.Reader
	var file *os.File
	if path == "-" {
		reader = os.Stdin
	} else {
		opened, err := os.Open(path)
		if err != nil {
			return nil, domain.E(domain.CodeValidation, "read %s", path).WithCause(err)
		}
		file = opened
		defer func() { _ = file.Close() }()
		reader = file
	}
	raw, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, domain.E(domain.CodeInternal, "read %s: %v", path, err).WithCause(err)
	}
	if int64(len(raw)) > limit {
		return nil, domain.E(domain.CodeValidation, "%s exceeds %d bytes", path, limit)
	}
	return raw, nil
}

func ensureEOF(dec *json.Decoder) error {
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return domain.E(domain.CodeValidation, "brief JSON has trailing content")
		}
		return domain.E(domain.CodeValidation, "invalid brief JSON: %v", err).WithCause(err)
	}
	return nil
}

func parseBriefAssets(values []string) ([]domain.BriefAsset, error) {
	var out []domain.BriefAsset
	for _, value := range values {
		id, rest, ok := strings.Cut(value, "=")
		if !ok || strings.TrimSpace(id) == "" {
			return nil, domain.E(domain.CodeValidation, "invalid --asset %q", value).
				WithHint("use --asset id=kind:label")
		}
		kind, label, ok := strings.Cut(rest, ":")
		if !ok {
			label = kind
			kind = "image"
		}
		out = append(out, domain.BriefAsset{
			ID: strings.TrimSpace(id), Kind: domain.AssetKind(strings.TrimSpace(kind)),
			Label: strings.TrimSpace(label),
		})
	}
	return out, nil
}

func shortDigest(hash string) string {
	if len(hash) > 12 {
		return hash[:12]
	}
	return hash
}

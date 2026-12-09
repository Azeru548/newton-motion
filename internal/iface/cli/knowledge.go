package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"newton/internal/app"
	"newton/internal/domain"
)

type recipeSummaryView struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Category    string   `json:"category"`
	Version     string   `json:"version"`
	Status      string   `json:"status"`
	Origin      string   `json:"origin"`
	DurationMS  int64    `json:"duration_ms"`
	Intent      []string `json:"intent,omitempty"`
	ProjectID   string   `json:"project_id,omitempty"`
	ContentHash string   `json:"content_hash,omitempty"`
	UpdatedAt   int64    `json:"updated_at,omitempty"`
	Score       float64  `json:"score,omitempty"`
}

type recipeDetailView struct {
	recipeSummaryView
	Document   domain.RecipeDocument  `json:"document"`
	Provenance domain.Provenance      `json:"provenance"`
	Findings   []domain.RecipeFinding `json:"findings,omitempty"`
}

type resolvedStepView struct {
	Primitive string         `json:"primitive"`
	Target    string         `json:"target"`
	Params    map[string]any `json:"params,omitempty"`
	StartMS   int64          `json:"start_ms"`
	EndMS     int64          `json:"end_ms"`
	Easing    domain.Easing  `json:"easing"`
}

type resolvedRecipeView struct {
	Name       string             `json:"name"`
	Category   string             `json:"category"`
	DurationMS int64              `json:"duration_ms"`
	Steps      []resolvedStepView `json:"steps"`
}

func toRecipeSummary(recipe domain.Recipe) recipeSummaryView {
	return recipeSummaryView{
		ID: recipe.ID.String(), Name: recipe.Name, Category: string(recipe.Category),
		Version: recipe.Version, Status: string(recipe.Status), Origin: string(recipe.Origin),
		DurationMS: int64(recipe.DurationMS), Intent: recipe.IntentTags,
		ProjectID: recipe.ProjectID.String(), ContentHash: recipe.ContentHash,
		UpdatedAt: int64(recipe.UpdatedAt),
	}
}

func toRecipeDetail(recipe domain.Recipe) recipeDetailView {
	return recipeDetailView{
		recipeSummaryView: toRecipeSummary(recipe), Document: recipe.Document,
		Provenance: recipe.Provenance, Findings: recipe.Findings,
	}
}

func (a *appCLI) newKnowledgeCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "knowledge",
		Short: "Extract and inspect motion knowledge",
		Args:  cobra.NoArgs,
		RunE:  func(cmd *cobra.Command, args []string) error { return cmd.Help() },
	}
	cmd.AddCommand(a.newKnowledgeExtractCmd())
	cmd.AddCommand(a.newKnowledgeListCmd())
	cmd.AddCommand(a.newKnowledgeShowCmd())
	return cmd
}

func (a *appCLI) newKnowledgeExtractCmd() *cobra.Command {
	var interpret bool
	cmd := &cobra.Command{
		Use:   "extract <reference-id>",
		Short: "Mine motion patterns and recipes from an analysed reference",
		Long: `Extract entrances, exits, transitions, transformations, camera movement and
timing from a reference's measured scenes.

Extraction is deterministic and idempotent: re-running it replaces the same
pattern ids and does not create recipe versions when the document is unchanged.
--interpret additionally asks the configured [llm] endpoint for claims the
measurements cannot express; those claims are stored with basis "inferred" and
never as observations.`,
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

			result, err := service.ExtractKnowledge(cmd.Context(), app.KnowledgeExtractionRequest{
				ReferenceID: args[0], Interpret: interpret,
			})
			if err != nil {
				return err
			}
			a.emitSuccess(result, func(w io.Writer) {
				fmt.Fprintf(w, "reference %s: %d patterns (%d observed, %d inferred), %d recipes\n",
					result.ReferenceID, result.Patterns, result.PatternsObserved,
					result.PatternsInferred, result.Recipes)
				if result.RecipesCreated > 0 || result.RecipeVersions > 0 {
					fmt.Fprintf(w, "  recipes: %d new, %d new versions\n",
						result.RecipesCreated, result.RecipeVersions)
				}
				if result.Interpreted {
					fmt.Fprintf(w, "  interpreted by %s\n", result.Model)
				}
			})
			return nil
		},
	}
	cmd.Flags().BoolVar(&interpret, "interpret", false, "ask the configured [llm] endpoint for inferred claims")
	return cmd
}

func (a *appCLI) newKnowledgeListCmd() *cobra.Command {
	var (
		reference     string
		kind          string
		behavior      string
		minConfidence float64
		minDuration   float64
		maxDuration   float64
		limit         int
		offset        int
	)
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List extracted motion patterns",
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

			patterns, err := service.ListPatterns(cmd.Context(), app.KnowledgeFilter{
				ProjectRef: a.projectRef(resolved), ReferenceID: reference,
				Kind: kind, Behavior: behavior, MinConfidence: minConfidence,
				MinDurationMS: secondsToMS(minDuration), MaxDurationMS: secondsToMS(maxDuration),
				Limit: limit, Offset: offset,
			})
			if err != nil {
				return err
			}
			a.emitSuccess(patterns, func(w io.Writer) {
				if len(patterns) == 0 {
					fmt.Fprintln(w, "no motion patterns; run newton knowledge extract <reference-id>")
					return
				}
				for _, pattern := range patterns {
					fmt.Fprintf(w, "%s  %-14s %-26s %s-%s  %.2f  %-8s %s\n",
						pattern.ID, pattern.Kind, pattern.Behavior,
						domain.Millis(pattern.Start), domain.Millis(pattern.End),
						pattern.Confidence, pattern.Basis, pattern.Citation)
				}
			})
			return nil
		},
	}
	cmd.Flags().StringVar(&reference, "reference", "", "only patterns from this reference")
	cmd.Flags().StringVar(&kind, "kind", "", "pattern kind: entrance, exit, transition, transformation, camera, timing, easing")
	cmd.Flags().StringVar(&behavior, "behavior", "", "behavior prefix, e.g. camera.pan or transition.")
	cmd.Flags().Float64Var(&minConfidence, "min-confidence", 0, "minimum confidence in [0,1]")
	cmd.Flags().Float64Var(&minDuration, "min-duration", 0, "minimum pattern duration in seconds")
	cmd.Flags().Float64Var(&maxDuration, "max-duration", 0, "maximum pattern duration in seconds")
	cmd.Flags().IntVar(&limit, "limit", 100, "maximum patterns to return")
	cmd.Flags().IntVar(&offset, "offset", 0, "skip this many patterns")
	return cmd
}

func (a *appCLI) newKnowledgeShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "show <pattern-id>",
		Short: "Show one pattern's evidence",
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
			pattern, err := service.GetPattern(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			a.emitSuccess(pattern, func(w io.Writer) {
				fmt.Fprintf(w, "%s  %s %s  %s-%s  %.2f %s\n", pattern.ID, pattern.Kind,
					pattern.Behavior, domain.Millis(pattern.Start), domain.Millis(pattern.End),
					pattern.Confidence, pattern.Basis)
				fmt.Fprintf(w, "  citation: %s\n", pattern.Citation)
				for _, evidence := range pattern.Evidence {
					observed := "inferred"
					if evidence.Observed {
						observed = "observed"
					}
					fmt.Fprintf(w, "  %s %s %s  confidence %.2f\n",
						evidence.Kind, observed, evidence.Ref, evidence.Confidence)
					if evidence.Detail != "" {
						fmt.Fprintf(w, "    %s\n", evidence.Detail)
					}
				}
			})
			return nil
		},
	}
}

func (a *appCLI) newPrimitiveCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "primitive",
		Short: "Inspect the typed primitive catalogue",
		Args:  cobra.NoArgs,
		RunE:  func(cmd *cobra.Command, args []string) error { return cmd.Help() },
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "list",
		Short: "List primitives and their groups",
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
			primitives, err := service.ListPrimitives(cmd.Context())
			if err != nil {
				return err
			}
			a.emitSuccess(primitives, func(w io.Writer) {
				for _, primitive := range primitives {
					fmt.Fprintf(w, "%-14s %-10s %s\n", primitive.Name, primitive.Group, primitive.Summary)
				}
			})
			return nil
		},
	})
	cmd.AddCommand(&cobra.Command{
		Use:   "show <name>",
		Short: "Show one primitive's parameters and constraints",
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
			primitive, err := service.GetPrimitive(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			a.emitSuccess(primitive, func(w io.Writer) {
				fmt.Fprintf(w, "%s  v%s  %s\n  %s\n", primitive.Name, primitive.Version,
					primitive.Group, primitive.Summary)
				for _, p := range primitive.Params {
					required := ""
					if p.Required {
						required = " required"
					}
					fmt.Fprintf(w, "  %-14s %-12s%s", p.Name, p.Type, required)
					if p.Default != nil {
						fmt.Fprintf(w, " default=%v", p.Default)
					}
					if len(p.Enum) > 0 {
						fmt.Fprintf(w, " enum=%s", strings.Join(p.Enum, "|"))
					}
					fmt.Fprintf(w, "  %s\n", p.Description)
				}
			})
			return nil
		},
	})
	return cmd
}

func (a *appCLI) newRecipeCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "recipe",
		Short: "Inspect, version and retrieve reusable recipes",
		Args:  cobra.NoArgs,
		RunE:  func(cmd *cobra.Command, args []string) error { return cmd.Help() },
	}
	cmd.AddCommand(a.newRecipeListCmd())
	cmd.AddCommand(a.newRecipeShowCmd())
	cmd.AddCommand(a.newRecipeVersionsCmd())
	cmd.AddCommand(a.newRecipePromoteCmd())
	cmd.AddCommand(a.newRecipeSearchCmd())
	return cmd
}

func (a *appCLI) newRecipeListCmd() *cobra.Command {
	var category, intent, status, name string
	var maxDuration float64
	var limit, offset int
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List recipes in the project and shared library",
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
			recipes, err := service.ListRecipes(cmd.Context(), app.RecipeFilter{
				ProjectRef: a.projectRef(resolved), Category: category, Intent: intent,
				Status: status, NamePrefix: name, MaxDurationMS: secondsToMS(maxDuration),
				Limit: limit, Offset: offset,
			})
			if err != nil {
				return err
			}
			views := make([]recipeSummaryView, len(recipes))
			for i, recipe := range recipes {
				views[i] = toRecipeSummary(recipe)
			}
			a.emitSuccess(views, func(w io.Writer) {
				if len(views) == 0 {
					fmt.Fprintln(w, "no recipes; run newton knowledge extract <reference-id>")
					return
				}
				for _, view := range views {
					fmt.Fprintf(w, "%s  v%s  %-12s %-11s %6s  %s\n", view.ID, view.Version,
						view.Category, view.Status, domain.Millis(view.DurationMS), view.Name)
				}
			})
			return nil
		},
	}
	cmd.Flags().StringVar(&category, "category", "", "transition, typography, product_reveal, camera, composition, emphasis")
	cmd.Flags().StringVar(&intent, "intent", "", "intent tag substring, e.g. reveal")
	cmd.Flags().StringVar(&status, "status", "", "draft, validated, promoted, rejected or incompatible")
	cmd.Flags().StringVar(&name, "name", "", "recipe name prefix")
	cmd.Flags().Float64Var(&maxDuration, "max-duration", 0, "maximum default duration in seconds")
	cmd.Flags().IntVar(&limit, "limit", 100, "maximum recipes to return")
	cmd.Flags().IntVar(&offset, "offset", 0, "skip this many recipes")
	return cmd
}

func (a *appCLI) newRecipeShowCmd() *cobra.Command {
	var version string
	var slotValues []string
	cmd := &cobra.Command{
		Use:   "show <recipe-id>",
		Short: "Show one recipe document, optionally resolved",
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
			recipe, err := service.GetRecipe(cmd.Context(), args[0], version)
			if err != nil {
				return err
			}
			data := struct {
				recipeDetailView
				Resolved *resolvedRecipeView `json:"resolved,omitempty"`
			}{recipeDetailView: toRecipeDetail(recipe)}
			if len(slotValues) > 0 {
				bindings, err := parseBindings(slotValues)
				if err != nil {
					return err
				}
				bound, _, err := service.ResolveRecipe(cmd.Context(), args[0], version, bindings)
				if err != nil {
					return err
				}
				view := resolvedRecipeView{
					Name: bound.Name, Category: string(bound.Category), DurationMS: bound.DurationMS,
				}
				for _, step := range bound.Steps {
					view.Steps = append(view.Steps, resolvedStepView{
						Primitive: step.Primitive, Target: step.Target, Params: step.Params,
						StartMS: step.StartMS, EndMS: step.EndMS, Easing: step.Easing,
					})
				}
				data.Resolved = &view
			}
			a.emitSuccess(data, func(w io.Writer) {
				view := data.recipeDetailView
				fmt.Fprintf(w, "%s  v%s  %s  %s  %s\n", view.ID, view.Version, view.Category,
					view.Status, view.Name)
				fmt.Fprintf(w, "  %s default  %s\n", domain.Millis(view.DurationMS), view.Document.Summary)
				if len(view.Document.Timeline) > 0 {
					for _, step := range view.Document.Timeline {
						fmt.Fprintf(w, "  %-14s %-10s %v  %v\n", step.Primitive, step.Target,
							step.Params, step.Easing.Type)
					}
				}
				if data.Resolved != nil {
					fmt.Fprintf(w, "  resolved: %d steps over %s\n",
						len(data.Resolved.Steps), domain.Millis(data.Resolved.DurationMS))
					for _, step := range data.Resolved.Steps {
						fmt.Fprintf(w, "    %s %s %d-%dms\n", step.Primitive, step.Target,
							step.StartMS, step.EndMS)
					}
				}
				for _, finding := range view.Findings {
					fmt.Fprintf(w, "  %s %s: %s\n", finding.Severity, finding.Path, finding.Message)
				}
			})
			return nil
		},
	}
	cmd.Flags().StringVar(&version, "version", "", "show a specific stored version")
	cmd.Flags().StringSliceVar(&slotValues, "slot", nil, "bind a slot, name=value (values parse as JSON when possible)")
	return cmd
}

func (a *appCLI) newRecipeVersionsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "versions <recipe-id>",
		Short: "List every stored revision of a recipe",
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
			versions, err := service.RecipeVersions(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			a.emitSuccess(versions, func(w io.Writer) {
				for _, version := range versions {
					fmt.Fprintf(w, "%s  %-11s  %s  %s\n", version.Version, version.Status,
						domain.Millis(version.CreatedAt), version.ContentHash[:min(12, len(version.ContentHash))])
				}
			})
			return nil
		},
	}
}

func (a *appCLI) newRecipePromoteCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "promote <recipe-id>",
		Short: "Promote the current revision into the reusable library",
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
			version, err := service.PromoteRecipe(cmd.Context(), args[0], a.projectRef(resolved))
			if err != nil {
				return err
			}
			data := struct {
				ID      string `json:"id"`
				Version string `json:"version"`
				Status  string `json:"status"`
			}{ID: args[0], Version: version, Status: string(domain.RecipePromoted)}
			a.emitSuccess(data, func(w io.Writer) {
				fmt.Fprintf(w, "recipe %s v%s promoted\n", data.ID, data.Version)
			})
			return nil
		},
	}
}

func (a *appCLI) newRecipeSearchCmd() *cobra.Command {
	var category, intent, status string
	var maxDuration float64
	var k int
	cmd := &cobra.Command{
		Use:   "search [query]",
		Short: "Retrieve recipes by filters and semantic similarity",
		Long: `Retrieve recipes from the project and shared library.

Filters resolve candidates before ranking; a non-empty query ranks only those
candidates by the recipe index. An empty query returns filtered recipes newest
first.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			query := ""
			if len(args) == 1 {
				query = args[0]
			}
			resolved, err := a.loadConfig()
			if err != nil {
				return err
			}
			service, err := a.newService(resolved)
			if err != nil {
				return err
			}
			defer func() { _ = service.Close() }()
			result, err := service.SearchRecipes(cmd.Context(), app.RecipeSearchRequest{
				ProjectRef: a.projectRef(resolved), Query: query, Category: category,
				Intent: intent, Status: status, MaxDurationMS: secondsToMS(maxDuration), K: k,
			})
			if err != nil {
				return err
			}
			views := struct {
				Query      string              `json:"query"`
				Candidates int                 `json:"candidates"`
				Returned   int                 `json:"returned"`
				Hits       []recipeSummaryView `json:"hits"`
			}{Query: result.Query, Candidates: result.Candidates, Returned: result.Returned}
			for _, hit := range result.Hits {
				view := toRecipeSummary(hit.Recipe)
				view.Score = hit.Score
				views.Hits = append(views.Hits, view)
			}
			a.emitSuccess(views, func(w io.Writer) {
				if len(views.Hits) == 0 {
					fmt.Fprintf(w, "no recipes (%d candidates)\n", views.Candidates)
					return
				}
				for _, hit := range views.Hits {
					score := ""
					if hit.Score != 0 {
						score = fmt.Sprintf("  %.3f", hit.Score)
					}
					fmt.Fprintf(w, "%s  %-12s %s%s\n", hit.ID, hit.Category, hit.Name, score)
				}
				fmt.Fprintf(w, "%d of %d candidates\n", views.Returned, views.Candidates)
			})
			return nil
		},
	}
	cmd.Flags().StringVar(&category, "category", "", "recipe category")
	cmd.Flags().StringVar(&intent, "intent", "", "intent tag substring")
	cmd.Flags().StringVar(&status, "status", "", "recipe status")
	cmd.Flags().Float64Var(&maxDuration, "max-duration", 0, "maximum default duration in seconds")
	cmd.Flags().IntVar(&k, "k", 10, "maximum hits to return (1-100)")
	return cmd
}

func parseBindings(values []string) (map[string]any, error) {
	out := map[string]any{}
	for _, value := range values {
		name, raw, ok := strings.Cut(value, "=")
		if !ok || strings.TrimSpace(name) == "" {
			return nil, domain.E(domain.CodeValidation, "invalid --slot %q", value).
				WithHint("use --slot name=value")
		}
		var parsed any
		if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
			parsed = raw
		}
		out[strings.TrimSpace(name)] = parsed
	}
	return out, nil
}

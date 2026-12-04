package cli

import (
	"fmt"
	"io"
	"math"

	"github.com/spf13/cobra"

	"newton/internal/app"
)

func (a *appCLI) newSearchCmd() *cobra.Command {
	var (
		k           int
		motion      string
		shotSize    string
		minDuration float64
		maxDuration float64
		dark        bool
		text        bool
		speech      bool
	)
	cmd := &cobra.Command{
		Use:   "search <query>",
		Short: "Search the reference library",
		Long: `Search analysed scenes across the project's reference library.

Filters are applied before ranking: a hit either satisfies every flag or is
not a candidate. An empty query returns the filtered scenes in reference
order; a non-empty query ranks them with the configured vector backend.

Every hit carries a citation (ref:<id>#<start>-<end>/<segment>) that another
command can resolve.`,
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

			result, err := service.Search(cmd.Context(), app.SearchRequest{
				ProjectRef: a.projectRef(resolved),
				Query:      query,
				K:          k,
				Filters: app.SearchFilters{
					Motion:        motion,
					ShotSize:      shotSize,
					MinDurationMS: secondsToMS(minDuration),
					MaxDurationMS: secondsToMS(maxDuration),
					Dark:          dark,
					Text:          text,
					Speech:        speech,
				},
			})
			if err != nil {
				return err
			}
			a.emitSuccess(result, func(w io.Writer) {
				if len(result.Hits) == 0 {
					fmt.Fprintf(w, "no matches (%d candidates)\n", result.Candidates)
					return
				}
				for _, hit := range result.Hits {
					score := ""
					if hit.Score != 0 {
						score = fmt.Sprintf("  score %.3f", hit.Score)
					}
					fmt.Fprintf(w, "%s  %s%s\n", hit.Citation, hit.Summary, score)
				}
				fmt.Fprintf(w, "%d of %d candidates\n", result.Returned, result.Candidates)
			})
			return nil
		},
	}
	cmd.Flags().IntVar(&k, "k", 10, "maximum hits to return (1-100)")
	cmd.Flags().StringVar(&motion, "motion", "", "motion family or category: static, pan, tilt, zoom, handheld, whip")
	cmd.Flags().StringVar(&shotSize, "shot-size", "", "framing: extreme_close, close, medium, wide, extreme_wide")
	cmd.Flags().Float64Var(&minDuration, "min-duration", 0, "minimum shot length in seconds")
	cmd.Flags().Float64Var(&maxDuration, "max-duration", 0, "maximum shot length in seconds")
	cmd.Flags().BoolVar(&dark, "dark", false, "only scenes with a dark palette")
	cmd.Flags().BoolVar(&text, "text", false, "only scenes with detected text overlay")
	cmd.Flags().BoolVar(&speech, "speech", false, "only scenes with speech in the transcript")
	return cmd
}

func secondsToMS(seconds float64) int64 {
	if seconds <= 0 {
		return 0
	}
	return int64(math.Round(seconds * 1000))
}

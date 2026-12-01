package cli

import (
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"newton/internal/app"
	"newton/internal/domain"
)

// initData is the stable JSON shape of `newton init`.
type initData struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	FPS    string `json:"fps"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	Config string `json:"config"`
}

func (a *appCLI) newInitCmd() *cobra.Command {
	var fps, size string
	cmd := &cobra.Command{
		Use:   "init <name>",
		Short: "Create a project and its .newton/config.toml",
		Long: `Create a project row and a .newton/config.toml in the current directory.

The row is authoritative; the file points commands at it. --fps and --size
default to the resolved configuration, and --project sets an explicit id.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			width, height, err := parseSize(size)
			if err != nil {
				return err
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

			project, err := service.InitProject(cmd.Context(), app.InitRequest{
				Name:      args[0],
				FPS:       fps,
				Size:      [2]int{width, height},
				ProjectID: a.project,
			})
			if err != nil {
				return err
			}
			data := initData{
				ID:     project.ID.String(),
				Name:   project.Name,
				FPS:    project.Rate.String(),
				Width:  project.Width,
				Height: project.Height,
				Config: ".newton/config.toml",
			}
			a.emitSuccess(data, func(w io.Writer) {
				fmt.Fprintf(w, "project %s created (%s)\n", data.Name, data.ID)
			})
			return nil
		},
	}
	cmd.Flags().StringVar(&fps, "fps", "", "frame rate (30, 30/1, 30000/1001 or 29.97)")
	cmd.Flags().StringVar(&size, "size", "", "frame size as WxH, e.g. 1920x1080")
	return cmd
}

// parseSize parses the --size value. Empty means "use the configured
// default". A malformed value is a validation error (exit 3), not a flag parse
// error: the flag itself parsed fine and the user needs to know what shape is
// expected.
func parseSize(raw string) (width, height int, err error) {
	if strings.TrimSpace(raw) == "" {
		return 0, 0, nil
	}
	w, h, found := strings.Cut(strings.TrimSpace(raw), "x")
	if !found {
		return 0, 0, domain.E(domain.CodeValidation, "invalid --size value %q", raw).
			WithHint("use WxH, e.g. 1920x1080")
	}
	width, errW := strconv.Atoi(strings.TrimSpace(w))
	height, errH := strconv.Atoi(strings.TrimSpace(h))
	if errW != nil || errH != nil {
		return 0, 0, domain.E(domain.CodeValidation, "invalid --size value %q", raw).
			WithHint("use WxH with integer dimensions, e.g. 1920x1080")
	}
	return width, height, nil
}

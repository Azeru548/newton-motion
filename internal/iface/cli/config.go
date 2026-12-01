package cli

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"
)

// configView is the stable JSON shape of `newton config show`: every resolved
// leaf with its value and the layer it came from. Values are strings because
// the merged map is the source of truth for --explain; a typed view would be a
// second representation that could disagree.
type configView struct {
	Path        string            `json:"path"`
	ProjectRoot string            `json:"project_root"`
	Values      map[string]string `json:"values"`
	Sources     map[string]string `json:"sources"`
}

func (a *appCLI) newConfigCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "config",
		Short: "Inspect the resolved configuration",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return cmd.Help()
		},
	}
	cmd.AddCommand(a.newConfigPathCmd())
	cmd.AddCommand(a.newConfigShowCmd())
	return cmd
}

// newConfigPathCmd prints the user configuration file path. It works outside a
// project: resolving where configuration *would* live is useful precisely when
// nothing is set up yet.
func (a *appCLI) newConfigPathCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "path",
		Short: "Print the user configuration file path",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			resolved, err := a.loadConfig()
			if err != nil {
				return err
			}
			data := struct {
				Path        string `json:"path"`
				Home        string `json:"home"`
				ProjectRoot string `json:"project_root,omitempty"`
			}{
				Path:        resolved.Paths.Config,
				Home:        resolved.Paths.Home,
				ProjectRoot: resolved.ProjectRoot,
			}
			a.emitSuccess(data, func(w io.Writer) {
				fmt.Fprintln(w, data.Path)
			})
			return nil
		},
	}
}

func (a *appCLI) newConfigShowCmd() *cobra.Command {
	var explain bool
	cmd := &cobra.Command{
		Use:   "show",
		Short: "Print the resolved configuration",
		Long: `Print every resolved configuration key.

With --explain, each line is followed by the layer that supplied it
(default, user, project, env or flag), which is what makes layered
configuration debuggable.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			resolved, err := a.loadConfig()
			if err != nil {
				return err
			}
			view := configView{
				Path:        resolved.Paths.Config,
				ProjectRoot: resolved.ProjectRoot,
				Values:      make(map[string]string),
				Sources:     make(map[string]string),
			}
			entries := resolved.Explain()
			for _, entry := range entries {
				view.Values[entry.Key] = entry.Value
				view.Sources[entry.Key] = entry.Source
			}
			a.emitSuccess(view, func(w io.Writer) {
				for _, entry := range entries {
					if explain {
						fmt.Fprintf(w, "%s = %s  (%s)\n", entry.Key, entry.Value, entry.Source)
						continue
					}
					fmt.Fprintf(w, "%s = %s\n", entry.Key, entry.Value)
				}
			})
			return nil
		},
	}
	cmd.Flags().BoolVar(&explain, "explain", false, "show which layer supplied each value")
	return cmd
}

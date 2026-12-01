package cli

import (
	"fmt"
	"io"
	"runtime"

	"github.com/spf13/cobra"
)

// versionData is the stable JSON shape of `newton version`.
type versionData struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
	Date    string `json:"date"`
	Go      string `json:"go"`
	OS      string `json:"os"`
	Arch    string `json:"arch"`
}

func (a *appCLI) newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print build information",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			data := versionData{
				Version: a.build.Version,
				Commit:  a.build.Commit,
				Date:    a.build.Date,
				Go:      runtime.Version(),
				OS:      runtime.GOOS,
				Arch:    runtime.GOARCH,
			}
			a.emitSuccess(data, func(w io.Writer) {
				fmt.Fprintf(w, "newton %s (%s, %s) go %s %s/%s\n",
					data.Version, data.Commit, data.Date, data.Go, data.OS, data.Arch)
			})
			return nil
		},
	}
}

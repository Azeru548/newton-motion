package cli

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"newton/internal/app"
)

// doctorData is the stable JSON shape of `doctor --json` (§9.2).
type doctorData struct {
	Version       string            `json:"version"`
	Commit        string            `json:"commit"`
	Date          string            `json:"date"`
	Go            string            `json:"go"`
	OS            string            `json:"os"`
	Arch          string            `json:"arch"`
	SchemaVersion int               `json:"schema_version"`
	Paths         map[string]string `json:"paths"`
	Checks        []app.Check       `json:"checks"`
}

func (a *appCLI) newDoctorCmd() *cobra.Command {
	var offline bool
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Report the health of the installation",
		Long: `Check every Phase 0 dependency and report pass, warn, fail or skip.

Warnings (a missing FFmpeg, an orphaned blob, low disk) never change the exit
code; a failed check exits 1. --offline is accepted and changes nothing in
Phase 0, where no check reaches the network.`,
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

			report, err := service.Doctor(cmd.Context(), app.DoctorOptions{
				Offline: offline,
				Build: app.Build{
					Version: a.build.Version,
					Commit:  a.build.Commit,
					Date:    a.build.Date,
				},
			})
			if err != nil {
				return err
			}

			if a.json {
				// ok mirrors the report: an agent reading only the envelope
				// must not see ok:true for an unhealthy installation.
				_ = json.NewEncoder(a.stdout).Encode(envelope{OK: report.OK(), Data: doctorData{
					Version:       report.Build.Version,
					Commit:        report.Build.Commit,
					Date:          report.Build.Date,
					Go:            report.Build.Go,
					OS:            report.Build.OS,
					Arch:          report.Build.Arch,
					SchemaVersion: report.SchemaVersion,
					Paths:         report.Paths,
					Checks:        report.Checks,
				}})
			} else if !a.quiet {
				writeDoctorText(a.stdout, report)
			}
			if !report.OK() {
				// The diagnosis is printed; this carries only the exit code.
				return &statusError{code: ExitError}
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&offline, "offline", false, "skip checks that need the network (a no-op in Phase 0)")
	return cmd
}

func writeDoctorText(w io.Writer, report app.Report) {
	for _, check := range report.Checks {
		fmt.Fprintf(w, "%s: %s", check.Name, check.Status)
		if check.Detail != "" {
			fmt.Fprintf(w, "  %s", check.Detail)
		}
		fmt.Fprintln(w)
		if check.Hint != "" {
			fmt.Fprintf(w, "  hint: %s\n", check.Hint)
		}
	}
	if report.OK() {
		fmt.Fprintln(w, "ok")
	} else {
		fmt.Fprintln(w, "unhealthy")
	}
}

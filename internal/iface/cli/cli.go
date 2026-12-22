// Package cli is Newton's human and script surface for Phase 0: version, init,
// doctor and config. It translates flags into application calls and results
// into text or a JSON envelope, and it owns the exit-code mapping. It contains
// no business rules — those live in app (NEWTON_ARCHITECTURE.md §2.2).
package cli

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/spf13/cobra"

	"newton/internal/app"
	"newton/internal/config"
	"newton/internal/domain"
	"newton/internal/obs"
	"newton/internal/ports"
)

// BuildInfo is injected by cmd/newton (decision A12): the CLI never guesses a
// version, and tests can pin one.
type BuildInfo struct {
	Version string
	Commit  string
	Date    string
}

// appCLI holds one invocation's flags, streams and logger. A fresh value per
// Execute keeps tests independent; nothing is package-global except the secret
// registry, which is process-wide by design.
type appCLI struct {
	build          BuildInfo
	stdout, stderr io.Writer

	project    string
	configPath string
	home       string
	logLevel   string
	json       bool
	quiet      bool

	log                  *slog.Logger
	command              string
	started              time.Time
	orchestrationProject string
}

// Execute runs one command line and returns the process exit code. main.go
// calls os.Exit with the result and contains no other logic.
func Execute(ctx context.Context, args []string, stdout, stderr io.Writer, build BuildInfo) int {
	a := &appCLI{build: build, stdout: stdout, stderr: stderr, started: time.Now()}
	root := a.newRoot()
	root.SetArgs(args)
	root.SetOut(stdout)
	root.SetErr(stderr)

	err := root.ExecuteContext(ctx)
	a.logCompletion(err)
	if err != nil {
		a.printError(err)
		return exitCode(err)
	}
	return ExitOK
}

func (a *appCLI) newRoot() *cobra.Command {
	root := &cobra.Command{
		Use:           "newton",
		Short:         "Reference-driven motion design",
		Long:          "Newton analyses reference videos and turns them into new motion design.\n\nPhase 1 ingests reference videos: it probes them, splits them into shots,\nmeasures motion, palette, framing, text and audio context deterministically,\nand indexes each scene for retrieval. Rendering arrives in later phases.",
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          cobra.NoArgs,
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
			a.command = cmd.CommandPath()
			return a.setupLogger()
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			return cmd.Help()
		},
	}
	root.CompletionOptions.DisableDefaultCmd = true
	root.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error {
		return &usageError{err: err}
	})

	flags := root.PersistentFlags()
	flags.StringVar(&a.project, "project", "", "project name or id to operate on")
	flags.BoolVar(&a.json, "json", false, "print a JSON envelope on stdout")
	flags.BoolVar(&a.quiet, "quiet", false, "suppress human-readable output")
	flags.StringVar(&a.logLevel, "log-level", "", "log level: debug, info, warn or error")
	flags.StringVar(&a.configPath, "config", "", "user configuration file (default ~/.newton/config.toml)")
	flags.StringVar(&a.home, "home", "", "state directory (default $NEWTON_HOME or ~/.newton)")

	root.AddCommand(a.newVersionCmd())
	root.AddCommand(a.newInitCmd())
	root.AddCommand(a.newDoctorCmd())
	root.AddCommand(a.newConfigCmd())
	root.AddCommand(a.newRefCmd())
	root.AddCommand(a.newAnalyzeCmd())
	root.AddCommand(a.newSearchCmd())
	root.AddCommand(a.newKnowledgeCmd())
	root.AddCommand(a.newPrimitiveCmd())
	root.AddCommand(a.newRecipeCmd())
	root.AddCommand(a.newBriefCmd())
	root.AddCommand(a.newDirectCmd())
	root.AddCommand(a.newStoryboardCmd())
	root.AddCommand(a.newRenderCmd())
	root.AddCommand(a.newQACmd())
	root.AddCommand(a.newRefineCmd())
	root.AddCommand(a.newProductionCmd())
	root.AddCommand(a.newOutputCmd())
	root.AddCommand(a.newAgentCmd())
	root.AddCommand(a.newOrchestrateCmd())
	root.AddCommand(a.newMCPCmd())
	root.AddCommand(a.newTUICmd())
	root.AddCommand(a.newSchemaCmd())
	return root
}

// setupLogger builds the process logger: --log-level beats NEWTON_LOG_LEVEL,
// which beats the CLI default of warn. JSON is on with --json or
// NEWTON_LOG=json, and always goes to stderr so stdout stays data.
func (a *appCLI) setupLogger() error {
	levelName := a.logLevel
	if levelName == "" {
		levelName = os.Getenv(obs.EnvLevel)
	}
	level, err := obs.ParseLevel(levelName)
	if err != nil {
		return &usageError{err: err}
	}
	a.log = obs.Setup(obs.Options{
		Level:  level,
		JSON:   a.json || obs.JSONFromEnv(os.Getenv),
		Writer: a.stderr,
	})
	return nil
}

// logCompletion writes exactly one record per command (§10). It carries the
// code, never the error message: a message can contain a path or, worse, a
// provider response that made it into an agent transcript.
func (a *appCLI) logCompletion(err error) {
	if a.log == nil {
		return
	}
	exit := exitCode(err)
	code := ""
	if err != nil {
		code = string(domain.CodeOf(err))
		if code == string(domain.CodeInternal) && !isTyped(err) {
			code = codeUsage
		}
	}
	a.log.Info("command finished",
		"command", a.command,
		"duration_ms", time.Since(a.started).Milliseconds(),
		"exit_code", exit,
		"error_code", code,
	)
}

func isTyped(err error) bool {
	var typed *domain.Error
	return errors.As(err, &typed)
}

// loadConfig resolves every configuration layer. Env is nil, meaning the real
// process environment; tests isolate with --home and cleared NEWTON_* vars.
func (a *appCLI) loadConfig() (config.Resolved, error) {
	return config.Load(config.Options{
		Home:       a.home,
		ConfigPath: a.configPath,
		ProjectID:  a.project,
	})
}

// newService assembles the application core. The clock is the real one here:
// ports.Clock is the seam tests replace, not a parameter the CLI exposes.
func (a *appCLI) newService(resolved config.Resolved) (*app.Service, error) {
	return app.New(app.Deps{Clock: systemClock{}, Config: resolved})
}

type systemClock struct{}

func (systemClock) Now() time.Time { return time.Now() }

var _ ports.Clock = systemClock{}

// projectRef is the project a command should open: --project when given,
// otherwise the [project] id from the merged configuration. An empty result is
// for the command to judge (decision 1).
func (a *appCLI) projectRef(resolved config.Resolved) string {
	if a.project != "" {
		return a.project
	}
	return resolved.Config.Project.ID
}

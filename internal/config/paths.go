package config

import (
	"os"
	"path/filepath"

	"newton/internal/domain"
)

// Paths is the on-disk layout of Newton's state (§5.6). Creating the
// directories is the caller's job, not the store's, so that a read-only
// command such as `doctor` does not mutate the filesystem.
type Paths struct {
	// Home is the state directory, e.g. ~/.newton or $NEWTON_HOME.
	Home string
	// Config is the user configuration file (--config when given).
	Config   string
	Database string
	Blobs    string
	Cache    string
	Models   string
}

// resolveHome applies the home precedence: --home, NEWTON_HOME, then
// os.UserHomeDir()/.newton (decision A16). Without a home there is nowhere to
// put the database, so this is a hard error with a way out.
func resolveHome(opts Options, env map[string]string) (string, error) {
	if opts.Home != "" {
		return filepath.Clean(opts.Home), nil
	}
	if home := env["NEWTON_HOME"]; home != "" {
		return filepath.Clean(home), nil
	}
	dir, err := os.UserHomeDir()
	if err != nil || dir == "" {
		return "", domain.E(domain.CodeConfig, "cannot determine the user home directory").
			WithCause(err).
			WithHint("set NEWTON_HOME to the directory that should hold Newton's state")
	}
	return filepath.Join(dir, ".newton"), nil
}

func resolvePaths(home, userConfig string) Paths {
	return Paths{
		Home:     home,
		Config:   userConfig,
		Database: filepath.Join(home, "newton.db"),
		Blobs:    filepath.Join(home, "blobs"),
		Cache:    filepath.Join(home, "cache"),
		Models:   filepath.Join(home, "models"),
	}
}

// discoverProject walks up from workDir looking for .newton/config.toml and
// returns both the directory that holds it and the file path. No project above
// workDir is not an error — see Resolved.ProjectRoot.
func discoverProject(workDir string) (root, configPath string, err error) {
	dir, err := filepath.Abs(workDir)
	if err != nil {
		return "", "", domain.E(domain.CodeConfig, "cannot resolve working directory %q", workDir).
			WithCause(err)
	}
	for {
		candidate := filepath.Join(dir, ".newton", "config.toml")
		info, statErr := os.Stat(candidate)
		switch {
		case statErr == nil:
			if info.IsDir() {
				return "", "", domain.E(domain.CodeConfig, "%s is a directory, not a file", candidate).
					WithHint("delete it and run newton init again")
			}
			return dir, candidate, nil
		case !os.IsNotExist(statErr):
			return "", "", domain.E(domain.CodeConfig, "cannot inspect %s", candidate).
				WithCause(statErr)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", "", nil
		}
		dir = parent
	}
}

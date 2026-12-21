package agents

import (
	"os"
	"path/filepath"
	"strings"

	"newton/internal/domain"
)

// ValidateWorkspace resolves and checks an explicitly assigned workspace. It
// rejects the filesystem root, Newton's own state directory, and any pair where
// one contains the other. This is a path boundary, not a filesystem sandbox:
// the child still has the user's OS permissions and can follow its own paths.
func ValidateWorkspace(raw, home string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", domain.E(domain.CodeValidation, "agent workspace is required").
			WithHint("pass --workspace with a dedicated directory")
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		return "", domain.E(domain.CodeValidation, "resolve agent workspace %q: %v", raw, err).WithCause(err)
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", domain.E(domain.CodeValidation, "agent workspace %q does not exist", raw).
			WithHint("create the directory before delegating to an agent").
			WithCause(err)
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return "", domain.E(domain.CodeValidation, "agent workspace %q is not a directory", raw).WithCause(err)
	}
	if isRoot(resolved) {
		return "", domain.E(domain.CodeValidation, "the filesystem root cannot be an agent workspace")
	}
	if strings.TrimSpace(home) != "" {
		homeAbs, err := filepath.Abs(home)
		if err == nil {
			if homeResolved, err := filepath.EvalSymlinks(homeAbs); err == nil {
				homeAbs = homeResolved
			}
			if samePath(resolved, homeAbs) || isWithin(homeAbs, resolved) || isWithin(resolved, homeAbs) {
				return "", domain.E(domain.CodeValidation,
					"agent workspace %q overlaps Newton's state directory", raw).
					WithHint("choose a workspace outside %s", homeAbs)
			}
		}
	}
	return resolved, nil
}

func isRoot(path string) bool {
	volume := filepath.VolumeName(path)
	rest := strings.TrimPrefix(path, volume)
	return rest == string(filepath.Separator) || rest == ""
}

func samePath(a, b string) bool {
	return filepath.Clean(a) == filepath.Clean(b)
}

func isWithin(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

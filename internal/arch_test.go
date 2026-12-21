// Package internal_test enforces the package boundaries of
// NEWTON_ARCHITECTURE.md §2.2 during `go test ./...`.
package internal_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"testing"
)

const modulePath = "newton"

// listedPackage is the subset of `go list -json` this test needs.
type listedPackage struct {
	ImportPath string
	Imports    []string
}

// importRule says what one package may import. Internal allowances are paths
// relative to the module ("internal/domain"); any package under an allowed
// path is allowed too.
type importRule struct {
	allowInternal []string
	allowExternal bool
	stdlibOnly    bool
	allowAll      bool
}

// ruleFor maps a package to its row of the §2.2 matrix. An unlisted package is
// reported as a violation: a new package must be classified deliberately.
func ruleFor(importPath string) (importRule, bool) {
	rel, ok := strings.CutPrefix(importPath, modulePath+"/")
	if !ok {
		return importRule{}, false
	}
	switch {
	case rel == "internal", rel == "internal/domain":
		return importRule{stdlibOnly: true}, true
	case isUnder(rel, "internal/ports/porttest"):
		// The shared contract suites assert port behaviour, so they import
		// the port and its value types — and a testing dependency, which is
		// stdlib.
		return importRule{allowInternal: []string{"internal/ports", "internal/domain"}}, true
	case isUnder(rel, "internal/ports/fakes"):
		// Fakes implement the ports, so they must import the port
		// package they fake (plan §5: ports/fakes holds the fakes).
		return importRule{allowInternal: []string{"internal/ports", "internal/domain"}}, true
	case isUnder(rel, "internal/ports"):
		return importRule{allowInternal: []string{"internal/domain"}}, true
	case rel == "internal/config":
		// Config validates project.id and project.fps with domain's parsers
		// rather than a second copy of them (plan §6.3, decision A8), so it
		// needs domain. It still must not reach ports, store, app or iface.
		return importRule{allowInternal: []string{"internal/domain"}, allowExternal: true}, true
	case rel == "internal/obs":
		return importRule{allowExternal: true}, true
	case isUnder(rel, "internal/llm"):
		// The provider registry reads merged provider/role configuration
		// and registers credentials with the redactor; it still cannot reach
		// the application or a transport interface.
		return importRule{
			allowInternal: []string{
				"internal/domain", "internal/ports", "internal/media",
				"internal/config", "internal/obs",
			},
			allowExternal: true,
		}, true
	case isUnder(rel, "internal/agents"):
		// Terminal-agent adapters own process execution and audit records.
		// They may read their configuration and redact records, but must not
		// call the application, store or pipeline.
		return importRule{
			allowInternal: []string{
				"internal/domain", "internal/ports", "internal/config", "internal/obs",
			},
			allowExternal: true,
		}, true
	case isUnder(rel, "internal/store"),
		isUnder(rel, "internal/embed"),
		isUnder(rel, "internal/media"),
		isUnder(rel, "internal/analysis"),
		isUnder(rel, "internal/asr"),
		isUnder(rel, "internal/raster"):
		// Adapters may read the analysis output of another adapter
		// (analysis uses media), but never application or transport.
		return importRule{
			allowInternal: []string{"internal/domain", "internal/ports", "internal/media"},
			allowExternal: true,
		}, true
	case isUnder(rel, "internal/index"):
		// The exact vector adapter reads the authoritative embedding table,
		// so it depends on the store; every other index backend keeps the
		// same shape (ADR-003).
		return importRule{
			allowInternal: []string{"internal/domain", "internal/ports", "internal/store"},
			allowExternal: true,
		}, true
	case isUnder(rel, "internal/knowledge"),
		isUnder(rel, "internal/compose"),
		isUnder(rel, "internal/eval"):
		return importRule{allowInternal: []string{"internal/domain", "internal/ports"}}, true
	case isUnder(rel, "internal/render"):
		// The executor schedules compiled plans and adapters; it decides no
		// composition and paints nothing itself.
		return importRule{allowInternal: []string{"internal/domain", "internal/ports", "internal/compose"}}, true
	case isUnder(rel, "internal/app"),
		isUnder(rel, "internal/pipeline"),
		isUnder(rel, "internal/jobs"):
		return importRule{
			allowInternal: []string{
				"internal/domain", "internal/ports", "internal/store",
				"internal/knowledge", "internal/compose", "internal/eval",
				"internal/llm", "internal/analysis", "internal/media",
				"internal/render", "internal/raster", "internal/config", "internal/obs",
				"internal/agents",
				// Phase 1 orchestration composes the embedder, the vector
				// index and the optional ASR client; they are adapters the
				// application layer is allowed to drive.
				"internal/embed", "internal/index", "internal/asr",
			},
			allowExternal: true,
		}, true
	case isUnder(rel, "internal/iface"):
		// The CLI also maps domain codes to exit codes and supplies the real
		// ports.Clock, so those two are surface concerns, not shortcuts
		// around app.
		return importRule{
			allowInternal: []string{
				"internal/app", "internal/config", "internal/obs",
				"internal/domain", "internal/ports", "internal/agents",
			},
			allowExternal: true,
		}, true
	case isUnder(rel, "cmd"):
		return importRule{allowAll: true}, true
	}
	return importRule{}, false
}

// checkImports is pure: it takes the package graph and returns violations.
func checkImports(pkgs []listedPackage) []string {
	var violations []string
	for _, p := range pkgs {
		if !strings.HasPrefix(p.ImportPath, modulePath+"/") {
			continue
		}
		rule, ok := ruleFor(p.ImportPath)
		if !ok {
			violations = append(violations, fmt.Sprintf(
				"%s: no row in the import matrix; add one to internal/arch_test.go", p.ImportPath))
			continue
		}
		if rule.allowAll {
			continue
		}
		for _, dep := range p.Imports {
			switch {
			case dep == "C":
				continue
			case dep == modulePath || strings.HasPrefix(dep, modulePath+"/"):
				// Module path is "newton", which has no dot, so this test must
				// come before the stdlib check.
				if rule.stdlibOnly {
					violations = append(violations, fmt.Sprintf(
						"%s: imports %s; this package must be stdlib-only", p.ImportPath, dep))
					continue
				}
				if !allowedInternal(dep, p.ImportPath, rule) {
					violations = append(violations, fmt.Sprintf(
						"%s: imports %s, which §2.2 does not allow", p.ImportPath, dep))
				}
			case isStdlib(dep):
				continue
			default:
				if !rule.allowExternal {
					violations = append(violations, fmt.Sprintf(
						"%s: imports %s; only the stdlib is allowed here", p.ImportPath, dep))
				}
			}
		}
	}
	sort.Strings(violations)
	return violations
}

func allowedInternal(dep, from string, rule importRule) bool {
	relDep, ok := strings.CutPrefix(dep, modulePath+"/")
	if !ok {
		return false
	}
	relFrom, _ := strings.CutPrefix(from, modulePath+"/")
	if relDep == relFrom || strings.HasPrefix(relDep, relFrom+"/") {
		return true
	}
	for _, allowed := range rule.allowInternal {
		if relDep == allowed || strings.HasPrefix(relDep, allowed+"/") {
			return true
		}
	}
	return false
}

func isUnder(path, prefix string) bool {
	return path == prefix || strings.HasPrefix(path, prefix+"/")
}

// isStdlib reports whether an import path is standard library: its first path
// element has no dot (module paths always do).
func isStdlib(importPath string) bool {
	first, _, _ := strings.Cut(importPath, "/")
	return !strings.Contains(first, ".")
}

func TestImportMatrix(t *testing.T) {
	pkgs, err := loadPackages(t)
	if err != nil {
		t.Fatalf("go list: %v", err)
	}

	seen := make(map[string]bool, len(pkgs))
	for _, p := range pkgs {
		seen[p.ImportPath] = true
	}
	// Guard against a pattern typo silently checking nothing.
	for _, want := range []string{"newton/internal", "newton/internal/domain", "newton/cmd/newton"} {
		if !seen[want] {
			t.Fatalf("go list did not report %s; the architecture test checked nothing", want)
		}
	}

	if violations := checkImports(pkgs); len(violations) > 0 {
		t.Fatalf("import matrix violations (NEWTON_ARCHITECTURE.md §2.2):\n%s", strings.Join(violations, "\n"))
	}
}

func TestCheckImportsDetectsViolations(t *testing.T) {
	tests := []struct {
		name string
		pkgs []listedPackage
		want []string
	}{
		{
			name: "clean graph",
			pkgs: []listedPackage{
				{ImportPath: "newton/internal/domain", Imports: []string{"errors", "time"}},
				{ImportPath: "newton/internal/ports", Imports: []string{"context", "newton/internal/domain"}},
				{ImportPath: "newton/internal/store/sqlite", Imports: []string{"newton/internal/domain", "newton/internal/ports", "modernc.org/sqlite"}},
				{ImportPath: "newton/internal/iface/cli", Imports: []string{"newton/internal/app", "github.com/spf13/cobra"}},
				{ImportPath: "newton/cmd/newton", Imports: []string{"newton/internal/iface/cli", "net/http"}},
			},
			want: nil,
		},
		{
			name: "domain imports external",
			pkgs: []listedPackage{
				{ImportPath: "newton/internal/domain", Imports: []string{"github.com/BurntSushi/toml"}},
			},
			want: []string{"newton/internal/domain: imports github.com/BurntSushi/toml; only the stdlib is allowed here"},
		},
		{
			name: "domain imports internal",
			pkgs: []listedPackage{
				{ImportPath: "newton/internal/domain", Imports: []string{"newton/internal/ports"}},
			},
			want: []string{"newton/internal/domain: imports newton/internal/ports; this package must be stdlib-only"},
		},
		{
			name: "iface imports store",
			pkgs: []listedPackage{
				{ImportPath: "newton/internal/iface/cli", Imports: []string{"newton/internal/store/sqlite"}},
			},
			want: []string{"newton/internal/iface/cli: imports newton/internal/store/sqlite, which §2.2 does not allow"},
		},
		{
			name: "ports imports app",
			pkgs: []listedPackage{
				{ImportPath: "newton/internal/ports", Imports: []string{"newton/internal/app"}},
			},
			want: []string{"newton/internal/ports: imports newton/internal/app, which §2.2 does not allow"},
		},
		{
			name: "unclassified package",
			pkgs: []listedPackage{
				{ImportPath: "newton/internal/services", Imports: nil},
			},
			want: []string{"newton/internal/services: no row in the import matrix; add one to internal/arch_test.go"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := checkImports(tt.pkgs)
			if strings.Join(got, "\n") != strings.Join(tt.want, "\n") {
				t.Fatalf("checkImports() = %q, want %q", got, tt.want)
			}
		})
	}
}

var (
	listOnce sync.Once
	listPkgs []listedPackage
	listErr  error
)

func loadPackages(t *testing.T) ([]listedPackage, error) {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go binary not in PATH; the import matrix cannot be listed")
	}
	listOnce.Do(func() {
		cmd := exec.Command("go", "list", "-json", modulePath+"/...")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			listErr = fmt.Errorf("%v: %s", err, strings.TrimSpace(stderr.String()))
			return
		}
		dec := json.NewDecoder(bytes.NewReader(out))
		for {
			var p listedPackage
			if err := dec.Decode(&p); err == io.EOF {
				return
			} else if err != nil {
				listErr = fmt.Errorf("decode go list output: %w", err)
				return
			}
			listPkgs = append(listPkgs, p)
		}
	})
	return listPkgs, listErr
}

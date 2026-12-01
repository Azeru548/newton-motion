package domain

import (
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ProjectStatus is the project's lifecycle state. The values match the
// project.status column (§5.3).
type ProjectStatus string

const (
	StatusDraft     ProjectStatus = "draft"
	StatusDirecting ProjectStatus = "directing"
	StatusApproved  ProjectStatus = "approved"
	StatusProducing ProjectStatus = "producing"
	StatusDone      ProjectStatus = "done"
	StatusFailed    ProjectStatus = "failed"
)

// Valid reports whether s is one of the six lifecycle states.
func (s ProjectStatus) Valid() bool {
	switch s {
	case StatusDraft, StatusDirecting, StatusApproved, StatusProducing, StatusDone, StatusFailed:
		return true
	}
	return false
}

// Project limits, from the Phase 0 plan §6.3 and the H.264 4:2:0 constraint.
const (
	MinProjectNameLen = 1
	MaxProjectNameLen = 64
	MinDimension      = 16
	MaxDimension      = 7680
)

// Project is the root aggregate's header. Persistence rows are separate types;
// this struct carries invariants and no struct tags (§5.2).
type Project struct {
	ID         ProjectID
	Name       string
	Rate       Rate
	Width      int
	Height     int
	Tokens     Theme
	Status     ProjectStatus
	LeaseOwner string // "" = unleased
	LeaseUntil *Millis
	CreatedAt  Millis
	UpdatedAt  Millis
}

// Palette holds the three colour roles, each a #RRGGBB string.
type Palette struct {
	BG     string
	Ink    string
	Accent string
}

// TypeScale names the two families and holds the size ramp in points.
type TypeScale struct {
	Display string
	Body    string
	Scale   []int
}

// Grid describes the layout grid.
type Grid struct {
	Cols   int
	Margin int
	Gutter int
}

// MotionDefaults are the direction's motion tokens (§10.3).
type MotionDefaults struct {
	Character     string
	DefaultEasing string
	CutOnBeat     bool
	MaxOverlapMS  int
}

// Theme is the serialised design-token document stored in project.tokens_json.
// Its JSON shape is the "tokens" object of §10.3.
type Theme struct {
	SchemaVersion int
	Palette       Palette
	Type          TypeScale
	Grid          Grid
	Motion        MotionDefaults
}

// DefaultTheme returns the v1 default tokens. The margin tracks the short edge
// so a 4K project is not laid out like a 720p one; the exact typographic scale
// is revisited with the display-face test (architecture U1).
func DefaultTheme(width, height int) Theme {
	short := width
	if height < short {
		short = height
	}
	margin := short / 20
	margin -= margin % 4
	if margin < 24 {
		margin = 24
	}
	return Theme{
		SchemaVersion: 1,
		Palette: Palette{
			BG:     "#0B0B0C",
			Ink:    "#F4F1EA",
			Accent: "#E4572E",
		},
		Type: TypeScale{
			Display: "Plex Sans Condensed 700",
			Body:    "Plex Sans 400",
			Scale:   []int{96, 64, 40, 28},
		},
		Grid: Grid{Cols: 12, Margin: margin, Gutter: 24},
		Motion: MotionDefaults{
			Character:     "decisive",
			DefaultEasing: "cubic(0.22,1,0.36,1)",
			CutOnBeat:     true,
			MaxOverlapMS:  120,
		},
	}
}

// Validate checks the token document. All failures are returned together.
func (t Theme) Validate() error {
	var problems []error
	if t.SchemaVersion != 1 {
		problems = append(problems, E(CodeValidation, "theme.schema_version: must be 1, got %d", t.SchemaVersion))
	}
	colors := []struct {
		key   string
		value string
	}{
		{"palette.bg", t.Palette.BG},
		{"palette.ink", t.Palette.Ink},
		{"palette.accent", t.Palette.Accent},
	}
	for _, c := range colors {
		if !isHexColor(c.value) {
			problems = append(problems, E(CodeValidation, "theme.%s: must be #RRGGBB, got %q", c.key, c.value))
		}
	}
	if strings.TrimSpace(t.Type.Display) == "" {
		problems = append(problems, E(CodeValidation, "theme.type.display: must not be empty"))
	}
	if strings.TrimSpace(t.Type.Body) == "" {
		problems = append(problems, E(CodeValidation, "theme.type.body: must not be empty"))
	}
	if len(t.Type.Scale) == 0 {
		problems = append(problems, E(CodeValidation, "theme.type.scale: must not be empty"))
	}
	for i, size := range t.Type.Scale {
		if size <= 0 {
			problems = append(problems, E(CodeValidation, "theme.type.scale[%d]: must be positive, got %d", i, size))
		}
	}
	if t.Grid.Cols <= 0 {
		problems = append(problems, E(CodeValidation, "theme.grid.cols: must be positive, got %d", t.Grid.Cols))
	}
	if t.Grid.Margin < 0 {
		problems = append(problems, E(CodeValidation, "theme.grid.margin: must be non-negative, got %d", t.Grid.Margin))
	}
	if t.Grid.Gutter < 0 {
		problems = append(problems, E(CodeValidation, "theme.grid.gutter: must be non-negative, got %d", t.Grid.Gutter))
	}
	if strings.TrimSpace(t.Motion.Character) == "" {
		problems = append(problems, E(CodeValidation, "theme.motion.character: must not be empty"))
	}
	if t.Motion.MaxOverlapMS < 0 {
		problems = append(problems, E(CodeValidation, "theme.motion.max_overlap_ms: must be non-negative, got %d", t.Motion.MaxOverlapMS))
	}
	return errors.Join(problems...)
}

// Validate checks every project invariant and returns the failures joined.
func (p Project) Validate() error {
	var problems []error
	if p.ID.IsZero() {
		problems = append(problems, E(CodeValidation, "project.id: must not be empty"))
	} else if _, err := ParseProjectID(p.ID.String()); err != nil {
		var typed *Error
		if errors.As(err, &typed) {
			problems = append(problems, E(CodeValidation, "project.id: %s", typed.Message).WithCause(err))
		} else {
			problems = append(problems, E(CodeValidation, "project.id: %v", err))
		}
	}
	if problem := projectNameProblem(p.Name); problem != "" {
		problems = append(problems, E(CodeValidation, "project.name: %s", problem))
	}
	if err := p.Rate.Validate(); err != nil {
		problems = append(problems, E(CodeValidation, "project.fps: %v", err).WithCause(err))
	}
	problems = append(problems, dimensionProblems("project.width", p.Width)...)
	problems = append(problems, dimensionProblems("project.height", p.Height)...)
	if !p.Status.Valid() {
		problems = append(problems, E(CodeValidation, "project.status: unknown status %q", p.Status))
	}
	if p.LeaseUntil != nil && p.LeaseOwner == "" {
		problems = append(problems, E(CodeValidation, "project.lease_until: set without lease_owner"))
	}
	if err := p.Tokens.Validate(); err != nil {
		problems = append(problems, err)
	}
	return errors.Join(problems...)
}

func projectNameProblem(name string) string {
	n := utf8.RuneCountInString(name)
	switch {
	case n < MinProjectNameLen:
		return "must not be empty"
	case n > MaxProjectNameLen:
		return "must be at most 64 characters"
	case strings.ContainsAny(name, `/\`):
		return "must not contain path separators"
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return "must not contain control characters"
		}
	}
	return ""
}

func dimensionProblems(key string, v int) []error {
	var problems []error
	if v < MinDimension || v > MaxDimension {
		problems = append(problems, E(CodeValidation, "%s: must be between %d and %d, got %d", key, MinDimension, MaxDimension, v))
	}
	if v%2 != 0 {
		problems = append(problems, E(CodeValidation, "%s: must be even (H.264 4:2:0 chroma), got %d", key, v))
	}
	return problems
}

func isHexColor(s string) bool {
	if len(s) != 7 || s[0] != '#' {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}

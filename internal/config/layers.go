package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"

	"newton/internal/domain"
)

// Layer names, ordered from lowest to highest precedence. They are the values
// stored in Resolved.Sources and printed by `config show --explain`.
const (
	SourceDefault = "default"
	SourceUser    = "user"
	SourceProject = "project"
	SourceEnv     = "env"
	SourceFlag    = "flag"
)

// Options selects what to load. Every field is optional; the zero value loads
// the user config for the current directory from the real environment.
type Options struct {
	// Home is the Newton state directory. Precedence: this field (--home),
	// then NEWTON_HOME, then os.UserHomeDir()/.newton (decision A16).
	Home string
	// ConfigPath overrides the user configuration file only, never the
	// project one (plan §6.1).
	ConfigPath string
	// ProjectID is the --project flag. When set it is the highest-precedence
	// source of project.id; otherwise the project file's id is used.
	ProjectID string
	// WorkDir is where project discovery starts, default ".".
	WorkDir string
	// Env injects the process environment for tests ("K=V"). A nil slice
	// means os.Environ().
	Env []string
}

// Resolved is a fully layered and validated configuration, plus the provenance
// that makes it explainable.
type Resolved struct {
	Config Config
	// Sources maps a dotted key path ("render.crf") to the layer that last
	// set it ("project", "env", "default", …).
	Sources map[string]string
	Paths   Paths
	// ProjectRoot is the directory holding .newton/config.toml, or "" when
	// none was found above WorkDir. A missing project config is not an error
	// here: `config path` and `doctor` must work outside a project, and the
	// caller decides whether a project is required (plan §6.4).
	ProjectRoot string

	// values holds the merged leaves keyed by dotted path, so Explain and
	// Sources share one key space.
	values map[string]any
}

// Entry is one line of `config show --explain`.
type Entry struct {
	Key    string
	Value  string
	Source string
}

// Explain returns every resolved key with its value and source layer, sorted
// by key so output is stable.
func (r Resolved) Explain() []Entry {
	entries := make([]Entry, 0, len(r.Sources))
	for key, source := range r.Sources {
		value, ok := r.values[key]
		if !ok {
			continue
		}
		entries = append(entries, Entry{Key: key, Value: formatValue(value), Source: source})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Key < entries[j].Key })
	return entries
}

// origin records which layer and file supplied a key path.
type origin struct {
	layer string
	file  string
}

// Load resolves every layer, decodes the merged result strictly into Config,
// validates it and reports where each value came from. Validation failures are
// joined, so one run reports every bad key (plan §6.3).
func Load(opts Options) (Resolved, error) {
	env, err := readEnv(opts.Env)
	if err != nil {
		return Resolved{}, err
	}

	home, err := resolveHome(opts, env)
	if err != nil {
		return Resolved{}, err
	}

	userPath := opts.ConfigPath
	explicitUser := userPath != ""
	if !explicitUser {
		userPath = filepath.Join(home, "config.toml")
	}

	workDir := opts.WorkDir
	if workDir == "" {
		workDir = "."
	}
	projectRoot, projectPath, err := discoverProject(workDir)
	if err != nil {
		return Resolved{}, err
	}

	merged := map[string]any{}
	origins := map[string]origin{}
	add := func(layer, file string, data map[string]any) {
		mergeInto(merged, data)
		recordOrigins(origins, layer, file, data)
	}

	add(SourceDefault, "", defaultLayer())

	if explicitUser {
		data, err := readTOMLFile(userPath)
		if err != nil {
			return Resolved{}, err
		}
		add(SourceUser, userPath, data)
	} else {
		data, found, err := readTOMLIfExists(userPath)
		if err != nil {
			return Resolved{}, err
		}
		if found {
			add(SourceUser, userPath, data)
		}
	}

	if projectRoot != "" {
		data, err := readTOMLFile(projectPath)
		if err != nil {
			return Resolved{}, err
		}
		add(SourceProject, projectPath, data)
	}

	envData, err := envLayer(env)
	if err != nil {
		return Resolved{}, err
	}
	add(SourceEnv, "", envData)

	if opts.ProjectID != "" {
		// The only v1 key a flag sets: --project (decision A2).
		add(SourceFlag, "", map[string]any{
			"project": map[string]any{"id": opts.ProjectID},
		})
	}

	cfg, md, err := decodeLayer(merged)
	if err != nil {
		return Resolved{}, decodeError(origins, err)
	}
	if unknown := md.Undecoded(); len(unknown) > 0 {
		paths := make([]string, 0, len(unknown))
		for _, key := range unknown {
			paths = append(paths, key.String())
		}
		errs := make([]error, 0, len(paths))
		for _, path := range outermostKeys(paths) {
			errs = append(errs, domain.E(domain.CodeConfig,
				"unknown configuration key %q in %s", path, originLabel(origins, path)).
				WithHint("remove it or check the spelling"))
		}
		return Resolved{}, errors.Join(errs...)
	}
	if err := cfg.validate(func(key string) string { return originLabel(origins, key) }); err != nil {
		return Resolved{}, err
	}

	return Resolved{
		Config:      cfg,
		Sources:     sourcesOf(merged, origins),
		Paths:       resolvePaths(home, userPath),
		ProjectRoot: projectRoot,
		values:      leavesOf(merged),
	}, nil
}

// readEnv turns "K=V" entries into a map. Later entries win, matching the
// behaviour of a process environment with duplicates.
func readEnv(env []string) (map[string]string, error) {
	if env == nil {
		env = os.Environ()
	}
	out := make(map[string]string, len(env))
	for _, entry := range env {
		name, value, ok := strings.Cut(entry, "=")
		if !ok || name == "" {
			return nil, domain.E(domain.CodeInternal, "malformed environment entry %q", entry)
		}
		out[name] = value
	}
	return out, nil
}

// readTOMLFile reads and type-checks one configuration file. The os error is
// never swallowed: it becomes the cause of a CodeConfig error naming the path.
func readTOMLFile(path string) (map[string]any, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, domain.E(domain.CodeConfig, "cannot read configuration file %s", path).
			WithCause(err).
			WithHint("check that the file exists and is readable")
	}
	var data map[string]any
	if _, err := toml.Decode(string(raw), &data); err != nil {
		return nil, domain.E(domain.CodeConfig, "cannot parse configuration file %s", path).
			WithDetail("%v", err).
			WithCause(err).
			WithHint("fix the TOML syntax; the message names the line")
	}
	if err := checkTypes(path, data); err != nil {
		return nil, err
	}
	return data, nil
}

// readTOMLIfExists is the optional-file form: an absent file is an empty
// layer, not an error.
func readTOMLIfExists(path string) (map[string]any, bool, error) {
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, domain.E(domain.CodeConfig, "cannot inspect configuration file %s", path).
			WithCause(err)
	}
	if info.IsDir() {
		return nil, false, domain.E(domain.CodeConfig, "%s is a directory, not a file", path).
			WithHint("remove it and run newton init again")
	}
	data, err := readTOMLFile(path)
	return data, true, err
}

// mergeInto deep-merges src over dst: tables merge, everything else — scalars
// and arrays — replaces.
func mergeInto(dst, src map[string]any) {
	for key, value := range src {
		if srcTable, ok := value.(map[string]any); ok {
			if dstTable, ok := dst[key].(map[string]any); ok {
				mergeInto(dstTable, srcTable)
				continue
			}
			cp := make(map[string]any, len(srcTable))
			mergeInto(cp, srcTable)
			dst[key] = cp
			continue
		}
		dst[key] = value
	}
}

// walk visits every node of a decoded TOML tree, tables included, passing the
// dotted path. Array values are leaves.
func walk(data map[string]any, prefix string, fn func(path string, v any)) {
	for key, value := range data {
		path := key
		if prefix != "" {
			path = prefix + "." + key
		}
		fn(path, value)
		if table, ok := value.(map[string]any); ok {
			walk(table, path, fn)
		}
	}
}

// recordOrigins notes the layer (and file) that supplied each node. Nodes are
// recorded as well as leaves so that a table replaced by a scalar, and an
// unknown table reported by MetaData.Undecoded, still resolve to a source.
func recordOrigins(into map[string]origin, layer, file string, data map[string]any) {
	walk(data, "", func(path string, _ any) {
		into[path] = origin{layer: layer, file: file}
	})
}

// originFor returns the origin of path, falling back to its longest known
// parent so that an unknown key is attributed to the file that contained it.
func originFor(origins map[string]origin, path string) (origin, bool) {
	for {
		if o, ok := origins[path]; ok {
			return o, true
		}
		i := strings.LastIndex(path, ".")
		if i < 0 {
			return origin{}, false
		}
		path = path[:i]
	}
}

// originLabel is the location printed in error messages: the file when the
// layer came from one, otherwise the layer name.
func originLabel(origins map[string]origin, path string) string {
	o, ok := originFor(origins, path)
	switch {
	case !ok:
		return SourceDefault
	case o.file != "":
		return o.file
	default:
		return o.layer
	}
}

// outermostKeys sorts paths and drops any path whose ancestor is also present.
// MetaData reports both an unknown table and its keys, and one typo should be
// one message.
func outermostKeys(paths []string) []string {
	sorted := append([]string(nil), paths...)
	sort.Strings(sorted)
	out := sorted[:0]
	for _, path := range sorted {
		covered := false
		for _, kept := range out {
			if kept == path || strings.HasPrefix(path, kept+".") {
				covered = true
				break
			}
		}
		if !covered {
			out = append(out, path)
		}
	}
	return out
}

// leavesOf flattens a decoded tree to dotted-path leaves, the same key space
// as Sources.
func leavesOf(values map[string]any) map[string]any {
	out := make(map[string]any, len(values))
	walk(values, "", func(path string, v any) {
		if _, isTable := v.(map[string]any); isTable {
			return
		}
		out[path] = v
	})
	return out
}

func sourcesOf(values map[string]any, origins map[string]origin) map[string]string {
	out := make(map[string]string, len(values))
	for path := range leavesOf(values) {
		if o, ok := origins[path]; ok {
			out[path] = o.layer
		}
	}
	return out
}

// decodeLayer encodes the merged map back to TOML and strict-decodes it once
// into Config. The round trip is what allows MetaData.Undecoded to report
// unknown keys against the struct rather than per layer (plan §6.1).
func decodeLayer(data map[string]any) (Config, toml.MetaData, error) {
	var buf strings.Builder
	if err := toml.NewEncoder(&buf).Encode(data); err != nil {
		return Config{}, toml.MetaData{}, err
	}
	var cfg Config
	md, err := toml.Decode(buf.String(), &cfg)
	if err != nil {
		return Config{}, md, err
	}
	return cfg, md, nil
}

// decodeError attaches the contributing files to a decode failure. Type
// mismatches are caught per layer by checkTypes, so this is the overflow and
// malformed-merge path.
func decodeError(origins map[string]origin, err error) error {
	files := make([]string, 0, 2)
	seen := map[string]bool{}
	for _, o := range origins {
		if o.file != "" && !seen[o.file] {
			seen[o.file] = true
			files = append(files, o.file)
		}
	}
	sort.Strings(files)
	where := "the built-in defaults"
	if len(files) > 0 {
		where = strings.Join(files, ", ")
	}
	return domain.E(domain.CodeConfig, "cannot decode configuration from %s", where).
		WithDetail("%v", err).
		WithCause(err)
}

// kind is the v1 type of a configuration leaf. It exists so that type errors
// name the file and key, and so that NEWTON_* strings can be parsed into the
// same types TOML would have produced — neither is available from the struct
// alone (plan §6.4: an unparseable variable names itself and its shape).
type kind int

const (
	kindString kind = iota
	kindInt
	kindFloat
	kindBool
	kindIntPair
	kindStringList
)

// fieldKinds lists every v1 leaf. `roles.*` is open-ended and handled by
// kindOf; a key absent from here is unknown to v1 and rejected by the strict
// decode.
var fieldKinds = map[string]kind{
	"project.id":               kindString,
	"project.name":             kindString,
	"project.fps":              kindString,
	"project.size":             kindIntPair,
	"analysis.level":           kindString,
	"analysis.proxy_height":    kindInt,
	"analysis.scdet_threshold": kindInt,
	"asr.base_url":             kindString,
	"asr.model":                kindString,
	"asr.api_key_env":          kindString,
	"asr.language":             kindString,
	"asr.timeout_ms":           kindInt,
	"embed.base_url":           kindString,
	"embed.model":              kindString,
	"embed.api_key_env":        kindString,
	"embed.dim":                kindInt,
	"embed.revision":           kindString,
	"embed.timeout_ms":         kindInt,
	"llm.base_url":             kindString,
	"llm.model":                kindString,
	"llm.api_key_env":          kindString,
	"llm.timeout_ms":           kindInt,
	"index.vector_backend":     kindString,
	"render.raster":            kindString,
	"render.crf":               kindInt,
	"render.keep_frames":       kindBool,
	"budget.per_render_usd":    kindFloat,
}

// tableNames are the v1 tables. A table name holding a scalar is a type error
// worth naming precisely; subkeys are checked individually.
var tableNames = map[string]bool{
	"project":   true,
	"roles":     true,
	"analysis":  true,
	"asr":       true,
	"embed":     true,
	"llm":       true,
	"providers": true,
	"agents":    true,
	"index":     true,
	"render":    true,
	"budget":    true,
}

func kindOf(path string) (kind, bool) {
	if role, ok := strings.CutPrefix(path, "roles."); ok && role != "" {
		return kindString, true
	}
	if k, ok := dynamicKind(path); ok {
		return k, true
	}
	k, ok := fieldKinds[path]
	return k, ok
}

// dynamicKind types the open-ended provider and agent tables. Only leaves are
// returned: the strict TOML decode remains responsible for rejecting fields
// that neither this table nor the target struct knows.
func dynamicKind(path string) (kind, bool) {
	parts := strings.SplitN(path, ".", 4)
	if len(parts) < 3 || parts[1] == "" {
		return 0, false
	}
	switch parts[0] {
	case "providers":
		if len(parts) == 4 && parts[2] == "headers" && parts[3] != "" {
			return kindString, true
		}
		if len(parts) != 3 {
			return 0, false
		}
		switch parts[2] {
		case "kind", "base_url", "model", "api_key_env":
			return kindString, true
		case "timeout_ms":
			return kindInt, true
		}
	case "agents":
		if len(parts) == 4 && parts[2] == "env" && parts[3] != "" {
			return kindString, true
		}
		if len(parts) != 3 {
			return 0, false
		}
		switch parts[2] {
		case "kind", "executable", "working_dir", "permissions", "model", "prompt_via":
			return kindString, true
		case "args", "capabilities", "task_types":
			return kindStringList, true
		case "timeout_ms":
			return kindInt, true
		case "max_output_bytes":
			return kindInt, true
		case "auto_approve":
			return kindBool, true
		}
	}
	return 0, false
}

// checkTypes validates one file layer's value types against fieldKinds. Doing
// this before the merge is what keeps type errors phrased as "file:key"
// instead of a line number in a synthetic TOML document.
func checkTypes(file string, data map[string]any) error {
	var problems []error
	walk(data, "", func(path string, v any) {
		if _, isTable := v.(map[string]any); isTable {
			return
		}
		if tableNames[path] {
			problems = append(problems, domain.E(domain.CodeConfig,
				"%s:%s: expected a table, got %s", file, path, tomlTypeName(v)))
			return
		}
		k, ok := kindOf(path)
		if !ok {
			return // unknown key: reported once, by the strict decode
		}
		if problem := k.check(v); problem != "" {
			problems = append(problems, domain.E(domain.CodeConfig,
				"%s:%s: %s", file, path, problem))
		}
	})
	return errors.Join(problems...)
}

func (k kind) check(v any) string {
	switch k {
	case kindString:
		if _, ok := v.(string); !ok {
			return "expected a string, got " + tomlTypeName(v)
		}
	case kindInt:
		if _, ok := v.(int64); !ok {
			return "expected an integer, got " + tomlTypeName(v)
		}
	case kindFloat:
		switch v.(type) {
		case float64, int64: // an integer literal is a valid budget
		default:
			return "expected a number, got " + tomlTypeName(v)
		}
	case kindBool:
		if _, ok := v.(bool); !ok {
			return "expected true or false, got " + tomlTypeName(v)
		}
	case kindIntPair:
		values, ok := v.([]any)
		if !ok {
			return "expected [width, height], got " + tomlTypeName(v)
		}
		if len(values) != 2 {
			return fmt.Sprintf("expected [width, height] with exactly two integers, got %d values", len(values))
		}
		for _, value := range values {
			if _, ok := value.(int64); !ok {
				return "expected [width, height] as two integers, got " + tomlTypeName(value)
			}
		}
	case kindStringList:
		values, ok := v.([]any)
		if !ok {
			return "expected an array of strings, got " + tomlTypeName(v)
		}
		for _, value := range values {
			if _, ok := value.(string); !ok {
				return "expected an array of strings, got " + tomlTypeName(value)
			}
		}
	}
	return ""
}

// parse converts a NEWTON_* value into the type the field has in TOML.
func (k kind) parse(raw string) (any, string) {
	t := strings.TrimSpace(raw)
	switch k {
	case kindString:
		return raw, ""
	case kindInt:
		n, err := strconv.ParseInt(t, 10, 64)
		if err != nil {
			return nil, fmt.Sprintf("expected an integer, got %q", raw)
		}
		return n, ""
	case kindFloat:
		f, err := strconv.ParseFloat(t, 64)
		if err != nil {
			return nil, fmt.Sprintf("expected a number, got %q", raw)
		}
		return f, ""
	case kindBool:
		if t == "1" {
			return true, ""
		}
		if t == "0" {
			return false, ""
		}
		b, err := strconv.ParseBool(t)
		if err != nil {
			return nil, fmt.Sprintf("expected true or false, got %q", raw)
		}
		return b, ""
	case kindIntPair:
		w, h, ok := strings.Cut(t, "x")
		if !ok {
			w, h, ok = strings.Cut(t, "X")
		}
		if !ok {
			return nil, fmt.Sprintf("expected WxH, got %q", raw)
		}
		width, errW := strconv.ParseInt(strings.TrimSpace(w), 10, 64)
		height, errH := strconv.ParseInt(strings.TrimSpace(h), 10, 64)
		if errW != nil || errH != nil {
			return nil, fmt.Sprintf("expected WxH with integer dimensions, got %q", raw)
		}
		return []any{width, height}, ""
	}
	return nil, "unsupported type"
}

// shape describes a field's accepted environment syntax for hints.
func (k kind) shape() string {
	switch k {
	case kindInt:
		return "an integer"
	case kindFloat:
		return "a number"
	case kindBool:
		return "true or false"
	case kindIntPair:
		return "WxH, e.g. 1920x1080"
	case kindStringList:
		return "an array of strings"
	}
	return "a string"
}

func tomlTypeName(v any) string {
	switch v.(type) {
	case string:
		return "string"
	case int64:
		return "integer"
	case float64:
		return "float"
	case bool:
		return "boolean"
	case []any:
		return "array"
	case map[string]any:
		return "table"
	}
	return fmt.Sprintf("%T", v)
}

// envLayer maps NEWTON_* variables onto dotted key paths. Mapping is by exact
// name derived from fieldKinds, not by splitting on underscores, because
// v1 field names contain underscores (proxy_height, per_render_usd). Names
// that match nothing (NEWTON_HOME, typos) are ignored: they may be control
// variables rather than config, and the strict decode stays authoritative for
// keys inside files.
func envLayer(env map[string]string) (map[string]any, error) {
	out := map[string]any{}
	paths := make([]string, 0, len(fieldKinds))
	for path := range fieldKinds {
		paths = append(paths, path)
	}
	sort.Strings(paths)

	var problems []error
	for _, path := range paths {
		name := envName(path)
		raw, ok := env[name]
		if !ok {
			continue
		}
		k, _ := kindOf(path)
		value, problem := k.parse(raw)
		if problem != "" {
			problems = append(problems, domain.E(domain.CodeConfig,
				"cannot use %s: %s", name, problem).
				WithHint("expected %s", k.shape()))
			continue
		}
		setPath(out, path, value)
	}
	return out, errors.Join(problems...)
}

// envName is the environment variable that sets path: NEWTON_RENDER_CRF.
func envName(path string) string {
	return "NEWTON_" + strings.ToUpper(strings.ReplaceAll(path, ".", "_"))
}

func setPath(dst map[string]any, path string, value any) {
	parts := strings.Split(path, ".")
	for _, part := range parts[:len(parts)-1] {
		next, ok := dst[part].(map[string]any)
		if !ok {
			next = map[string]any{}
			dst[part] = next
		}
		dst = next
	}
	dst[parts[len(parts)-1]] = value
}

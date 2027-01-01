package config

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/stranger74x/ilmek/internal/agent"
)

// ProjectConfigFile is the filename looked for at a project root.
const ProjectConfigFile = ".ilmek.toml"

// UniversalKeyword is the special "container" value meaning: use the
// per-project universal container (name derived deterministically from the
// project root - see internal/naming).
const UniversalKeyword = "universal"

// SelfName is the name the binary answers to as the CLI (see main).
const SelfName = "ilmek"

// checkKeys fails on any key in section that is not one of allowed. A
// misspelled key ("moutn") would otherwise be ignored without a word, and
// the setting it was meant to carry would quietly stay at its default. Keys
// of the other form of a section (see otherForm) are only used to guess what
// a misspelling was meant to be: `lsp` for `lsps` must not be reported as
// "expected container, mount", which sends you looking in the wrong place.
func checkKeys(doc Doc, section string, allowed ...string) error {
	return checkKeysHint(doc, section, allowed, nil)
}

func checkKeysHint(doc Doc, section string, allowed, otherForm []string) error {
	// Zero-alloc happy path: track only the lexicographically smallest unknown key.
	bad := ""
	hasBad := false
	for k := range doc.sections[section] {
		known := false
		for _, a := range allowed {
			if k == a {
				known = true
				break
			}
		}
		if !known && (!hasBad || k < bad) {
			bad = k
			hasBad = true
		}
	}
	if !hasBad {
		return nil
	}
	msg := fmt.Sprintf("unknown key %q (expected %s", bad, strings.Join(allowed, ", "))
	if len(otherForm) > 0 {
		msg += "; or, for a block of servers, " + strings.Join(otherForm, ", ")
	}
	msg += ")"
	if guess := closestKey(bad, append(append([]string{}, allowed...), otherForm...)); guess != "" {
		msg += fmt.Sprintf(" - did you mean %q?", guess)
	}
	return errors.New(msg)
}

// closestKey is the candidate that key is most likely a misspelling of, or ""
// when none is close enough (two edits, and fewer than half the letters).
func closestKey(key string, candidates []string) string {
	best, bestDist := "", 3
	for _, c := range candidates {
		d := editDistance(key, c)
		if d < bestDist && d*2 < utf8.RuneCountInString(c) {
			best, bestDist = c, d
		}
	}
	return best
}

// editDistance is the Levenshtein distance between a and b.
func editDistance(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	prev := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur := make([]int, len(rb)+1)
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(rb)]
}

// checkBinaryName rejects names that cannot be a shim. The name becomes a
// file in the shims directory, and a project's .ilmek.toml may come
// from a repository that is not yours: "../../.local/bin/git" must not
// make `sync` plant a link outside that directory. A shim also can only be
// reached by its plain file name, and two names are taken by the binary
// itself (the CLI and the in-container agent).
func checkBinaryName(name string) error {
	lower := strings.ToLower(name)
	stem := strings.TrimSuffix(lower, ".exe")
	switch {
	case name == "" || name == "." || name == "..",
		strings.ContainsAny(name, `/\:"<>|?*`+"\x00"),
		strings.HasPrefix(name, "-"),
		hasSpaceOrControl(name):
		return fmt.Errorf("%q is not a usable program name (no empty names, whitespace, leading '-', or path/filename-reserved characters)", name)
	case stem == SelfName, strings.HasPrefix(lower, agent.NamePrefix):
		return fmt.Errorf("%q is reserved for ilmek itself", name)
	case isWindowsDeviceName(stem):
		return fmt.Errorf("%q is a reserved Windows device name", name)
	}
	return nil
}

func hasSpaceOrControl(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] <= 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

func hasControlChars(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

func isWindowsDeviceName(stem string) bool {
	if dot := strings.IndexByte(stem, '.'); dot >= 0 {
		stem = stem[:dot]
	}
	switch stem {
	case "con", "prn", "aux", "nul",
		"com1", "com2", "com3", "com4", "com5", "com6", "com7", "com8", "com9",
		"lpt1", "lpt2", "lpt3", "lpt4", "lpt5", "lpt6", "lpt7", "lpt8", "lpt9":
		return true
	}
	return false
}

// checkContainer accepts UniversalKeyword or an OCI container name
// ([a-zA-Z0-9][a-zA-Z0-9_.-]*), optionally containing the "{name}"
// placeholder (which is checked again after substitution in ResolveContainer).
func checkContainer(name string) error {
	if name == "" {
		return fmt.Errorf("the container name is empty")
	}
	if err := checkResolvedContainer(strings.ReplaceAll(name, "{name}", "x")); err != nil {
		return fmt.Errorf("%q is not a container name", name)
	}
	return nil
}

// checkResolvedContainer checks that name is a valid OCI container name:
// [a-zA-Z0-9][a-zA-Z0-9_.-]*.
func checkResolvedContainer(name string) error {
	if name == "" {
		return fmt.Errorf("the container name is empty")
	}
	for i, c := range name {
		alnum := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
		if !alnum && (i == 0 || !strings.ContainsRune("_.-", c)) {
			return fmt.Errorf("%q is not a container name", name)
		}
	}
	return nil
}

// checkMount requires an absolute in-container path other than "/": a
// relative one never matches the absolute paths a server sends, and "/"
// has no project directory to map.
func checkMount(mount string) error {
	if !strings.HasPrefix(mount, "/") || path.Clean(mount) == "/" {
		return fmt.Errorf("mount %q must be an absolute path inside the container (and not just \"/\")", mount)
	}
	if hasControlChars(mount) {
		return fmt.Errorf("mount %q must not contain control characters", mount)
	}
	return nil
}

// Route describes where a single LSP binary name should be routed.
type Route struct {
	// Container is either UniversalKeyword or a literal container name
	// (e.g. one started by the project's own compose.yaml). May contain
	// the literal placeholder "{name}", replaced at resolution time (see
	// ResolveContainer) with the project directory's own basename.
	Container string
	// Mount is the path the project root is bound to *inside* the
	// container (this is "C" in the H/C/R model). May contain the
	// literal placeholder "{name}", replaced at resolution time (see
	// ResolveMount) with the project directory's own basename - so the
	// same universal container's mount path stays recognizable per
	// project (e.g. /workspaces/backend) instead of every project
	// flattening to the same generic /workspaces. Purely cosmetic/robustness
	// - the H/C/R translation itself works identically either way - but it
	// matters for editors that canonicalize file:// URIs from the LSP:
	// a distinct mount name is one less thing that can look ambiguous.
	Mount string
}

// ResolveContainer substitutes "{name}" in Container with projectRoot's own
// basename and checks that the result is a valid OCI container name
// ([a-zA-Z0-9][a-zA-Z0-9_.-]*). A Container with no placeholder is returned
// unchanged.
func (r Route) ResolveContainer(projectRoot string) (string, error) {
	if !strings.Contains(r.Container, "{name}") {
		return r.Container, nil
	}
	base := filepath.Base(filepath.Clean(projectRoot))
	resolved := strings.ReplaceAll(r.Container, "{name}", base)
	if err := checkResolvedContainer(resolved); err != nil {
		return "", fmt.Errorf("container %q (from %q with {name}=%q) is not a valid container name: "+
			"must start with a letter or digit and use only letters, digits, '_', '.' or '-'",
			resolved, r.Container, base)
	}
	return resolved, nil
}

// ResolveMount substitutes "{name}" in Mount with projectRoot's own
// basename. A Mount with no placeholder is returned unchanged.
func (r Route) ResolveMount(projectRoot string) string {
	if !strings.Contains(r.Mount, "{name}") {
		return r.Mount
	}
	return strings.ReplaceAll(r.Mount, "{name}", filepath.Base(filepath.Clean(projectRoot)))
}

// CurrentConfigVersion is written into ~/.config/ilmek/config.toml by
// `ilmek setup`. Bump this only on structural or layout changes (new or
// renamed core files, config schema changes, or directory layout shifts) so
// `ilmek doctor` advises users to export fresh defaults with `ilmek setup --to`
// for a directory diff. Routine content updates to existing defaults keep the
// same version and can be reviewed in place with `ilmek setup --diff`.
const CurrentConfigVersion = 1

// DefaultTemplate is the template folder used by `ilmek init` when -t /
// --template is not given.
const DefaultTemplate = "default"

// Root holds the top-level ~/.config/ilmek/config.toml settings.
type Root struct {
	OCIEngine     string // "podman" (default) or "docker"
	ConfigVersion int    // 0 if unset in config.toml
	HelpPager     string // optional command for `ilmek help <topic>` on a TTY
}

// inDir is the path of name inside Dir().
func inDir(name string) (string, error) {
	d, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, name), nil
}

// RootConfigPath returns ~/.config/ilmek/config.toml.
func RootConfigPath() (string, error) { return inDir("config.toml") }

// DefinitionsPath returns ~/.config/ilmek/definitions.toml (the
// universal, machine-wide LSP routing table).
func DefinitionsPath() (string, error) { return inDir("definitions.toml") }

// UniversalComposePath returns ~/.config/ilmek/universal-compose.yaml.
func UniversalComposePath() (string, error) { return inDir("universal-compose.yaml") }

// UniversalGitComposePath returns ~/.config/ilmek/universal-compose.git.yaml:
// the small second compose file that up/down add only for a project that has
// a .git.
func UniversalGitComposePath() (string, error) { return inDir("universal-compose.git.yaml") }

// UniversalDir returns ~/.config/ilmek/universal (the build context for the
// default universal Containerfile).
func UniversalDir() (string, error) { return inDir("universal") }

// UniversalContainerfilePath returns ~/.config/ilmek/universal/Containerfile.
func UniversalContainerfilePath() (string, error) {
	return inDir(filepath.Join("universal", "Containerfile"))
}

// TemplatesDir returns ~/.config/ilmek/templates.
func TemplatesDir() (string, error) { return inDir("templates") }

// TemplateDir returns ~/.config/ilmek/templates/<name>.
func TemplateDir(name string) (string, error) {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\:`+"\x00") {
		return "", fmt.Errorf("invalid template name %q", name)
	}
	return inDir(filepath.Join("templates", name))
}

// LoadRoot loads the top-level engine settings.
func LoadRoot() (Root, error) {
	cfgPath, err := RootConfigPath()
	if err != nil {
		return Root{}, err
	}
	doc, err := ParseFile(cfgPath)
	if errors.Is(err, fs.ErrNotExist) {
		return Root{OCIEngine: "podman"}, nil
	}
	if err != nil {
		return Root{}, fmt.Errorf("%s: %w", cfgPath, err)
	}
	if err := checkKeys(doc, "", "oci_engine", "config_version", "help_pager"); err != nil {
		return Root{}, fmt.Errorf("%s: %w", cfgPath, err)
	}
	if sections := doc.Sections(); len(sections) > 0 {
		return Root{}, fmt.Errorf("%s: unexpected section [%s]", cfgPath, sections[0])
	}
	var cfgVer int
	if raw, ok, err := doc.GetString("", "config_version"); err != nil {
		return Root{}, fmt.Errorf("%s: %w", cfgPath, err)
	} else if ok {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 {
			return Root{}, fmt.Errorf("%s: config_version must be a positive integer string, got %q", cfgPath, raw)
		}
		cfgVer = v
	}
	engine := "podman"
	if raw, ok, err := doc.GetString("", "oci_engine"); err != nil {
		return Root{}, fmt.Errorf("%s: %w", cfgPath, err)
	} else if ok {
		engine = strings.TrimSpace(raw)
		if engine == "" {
			return Root{}, fmt.Errorf("%s: oci_engine must not be empty", cfgPath)
		}
	}
	pager, _, err := doc.GetString("", "help_pager")
	if err != nil {
		return Root{}, fmt.Errorf("%s: %w", cfgPath, err)
	}
	return Root{
		OCIEngine:     engine,
		ConfigVersion: cfgVer,
		HelpPager:     strings.TrimSpace(pager),
	}, nil
}

// routesFromDoc reads doc into a routing table, accepting three forms
// that can be freely mixed in the same file:
//
//   - Shorthand (top-level key = value, before any [section] header) -
//     the fast-to-write everyday form for a one-off entry:
//
//     rust-analyzer = "universal:/workspace"
//     clangd        = "my-project-dev:/src"
//
//     "container:mount" - split on the first ':'; the mount side must be
//     an absolute in-container path (container names never contain '/',
//     so this split is unambiguous).
//
//   - Block ([container-name] section with a "mount" and an "lsps"
//     array) - state the container+mount rule ONCE and flatly list every
//     binary name that follows it, instead of repeating "container:mount"
//     per entry. The section name itself IS the container (so
//     [universal] routes to the universal container; any other section
//     name is a literal container name, exactly like the shorthand/
//     expanded forms' "container" value):
//
//     [universal]
//     mount = "/workspaces/{name}"
//     lsps = ["yaml-language-server", "bash-language-server", "taplo"]
//
//   - Expanded ([binary-name] section with explicit container/mount
//     keys) - one binary per section, spelled out, the escape hatch for
//     a single entry that needs something the other two forms can't
//     express without inventing new punctuation:
//
//     [rust-analyzer]
//     container = "universal"
//     mount = "/workspace"
//
// A section is read as the block form if it has an "lsps" key, and as
// the expanded form otherwise (it must then have "container"). A name
// defined via a section (either form) overrides the same name defined
// via shorthand in the same file - the more explicit form wins. The same
// name in two different sections is an error.
func routesFromDoc(doc Doc) (map[string]Route, error) {
	out := map[string]Route{}

	for _, rawName := range doc.Keys("") {
		name := rawName
		switch {
		case strings.HasPrefix(rawName, `"`):
			var err error
			if name, err = unquoteString(rawName); err != nil {
				return nil, fmt.Errorf("%s: %w", rawName, err)
			}
		case strings.HasPrefix(rawName, `'`):
			return nil, fmt.Errorf("%s: single-quoted keys are not supported (use double quotes or a bare name)", rawName)
		}
		val, _, err := doc.GetString("", rawName)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		route, err := parseShorthand(val)
		if err == nil {
			err = checkBinaryName(name)
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if _, dup := out[name]; dup {
			return nil, fmt.Errorf("key %q is set twice", name)
		}
		out[name] = route
	}

	// Which section defined each binary name: the same name in two
	// different sections has no meaningful winner (a file has no order
	// between sections as far as this parser is concerned), so it is an
	// error rather than a coin toss.
	definedIn := map[string]string{}
	define := func(binaryName, section string, route Route) error {
		if err := checkBinaryName(binaryName); err != nil {
			return fmt.Errorf("[%s]: %w", section, err)
		}
		if prev, ok := definedIn[binaryName]; ok && prev != section {
			return fmt.Errorf("%q is defined in both [%s] and [%s]", binaryName, prev, section)
		}
		definedIn[binaryName] = section
		out[binaryName] = route
		return nil
	}

	for _, name := range doc.Sections() {
		if strings.HasSuffix(name, formatSuffix) {
			continue // a container's formatters: see formatRulesFromDoc
		}
		if _, hasLsps := doc.GetValue(name, "lsps"); hasLsps {
			if err := checkKeys(doc, name, "mount", "lsps", "format-timeout"); err != nil {
				return nil, fmt.Errorf("[%s]: %w", name, err)
			}
			lspsRaw, _, err := doc.GetArrayRaw(name, "lsps")
			if err != nil {
				return nil, fmt.Errorf("[%s].lsps: %w", name, err)
			}
			mount, ok, err := doc.GetString(name, "mount")
			if err != nil {
				return nil, fmt.Errorf("[%s]: %w", name, err)
			}
			if !ok {
				return nil, fmt.Errorf("[%s]: block form (has 'lsps') requires 'mount'", name)
			}
			if err := errors.Join(checkContainer(name), checkMount(mount)); err != nil {
				return nil, fmt.Errorf("[%s]: %w", name, err)
			}
			binaries, err := ParseArray(lspsRaw)
			if err != nil {
				return nil, fmt.Errorf("[%s].lsps: %w", name, err)
			}
			for _, binaryName := range binaries {
				if err := define(binaryName, name, Route{Container: name, Mount: mount}); err != nil {
					return nil, err
				}
			}
			continue
		}
		if err := checkKeysHint(doc, name, []string{"container", "mount"}, []string{"mount", "lsps", "format-timeout"}); err != nil {
			return nil, fmt.Errorf("[%s]: %w", name, err)
		}
		container, ok, err := doc.GetString(name, "container")
		if err != nil {
			return nil, fmt.Errorf("[%s]: %w", name, err)
		}
		if !ok {
			return nil, fmt.Errorf(
				"[%s]: missing 'container' (for a single-binary entry) or 'lsps' (for a block of them)", name)
		}
		mount, ok, err := doc.GetString(name, "mount")
		if err != nil {
			return nil, fmt.Errorf("[%s]: %w", name, err)
		}
		if !ok {
			return nil, fmt.Errorf("[%s]: missing required key 'mount'", name)
		}
		if err := errors.Join(checkContainer(container), checkMount(mount)); err != nil {
			return nil, fmt.Errorf("[%s]: %w", name, err)
		}
		if err := define(name, name, Route{Container: container, Mount: mount}); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// parseShorthand parses the "container:mount" fast-path syntax.
func parseShorthand(value string) (Route, error) {
	container, mount, ok := strings.Cut(value, ":")
	if !ok {
		return Route{}, fmt.Errorf(
			`expected "container:/path/inside/container" shorthand, got %q`, value)
	}
	if err := errors.Join(checkContainer(container), checkMount(mount)); err != nil {
		return Route{}, err
	}
	return Route{Container: container, Mount: mount}, nil
}

// loadRoutes reads the routing table in the file at path. A file that does
// not exist is an empty table, not an error.
func loadRoutes(path string) (map[string]Route, error) {
	doc, err := ParseFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]Route{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	routes, err := routesFromDoc(doc)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return routes, nil
}

// LoadUniversal loads ~/.config/ilmek/definitions.toml (empty table
// if there is none).
func LoadUniversal() (map[string]Route, error) {
	path, err := DefinitionsPath()
	if err != nil {
		return nil, err
	}
	return loadRoutes(path)
}

// LoadProject loads <projectRoot>/.ilmek.toml (empty table if there
// is none: the project then relies purely on the universal definitions).
func LoadProject(projectRoot string) (map[string]Route, error) {
	return loadRoutes(filepath.Join(projectRoot, ProjectConfigFile))
}

// Where a resolved route was defined.
const (
	SourceProject   = "project"   // <projectRoot>/.ilmek.toml
	SourceUniversal = "universal" // ~/.config/ilmek/definitions.toml
)

// SourcedRoute is a Route together with its binary name and which table
// it came from - what `ilmek status` needs to show, and what
// Resolve flattens into a plain lookup map.
type SourcedRoute struct {
	Name   string
	Source string // SourceProject or SourceUniversal
	Route
}

// ResolveSourced loads the universal table and layers the project-specific
// table on top of it (project entries win on a per-binary-name basis), per
// the "project overrides universal" rule, remembering where each surviving
// entry came from. An empty projectRoot means no project table. The result
// is sorted by binary name.
func ResolveSourced(projectRoot string) ([]SourcedRoute, error) {
	universal, err := LoadUniversal()
	if err != nil {
		return nil, err
	}
	project := map[string]Route{}
	if projectRoot != "" {
		if project, err = LoadProject(projectRoot); err != nil {
			return nil, err
		}
	}
	merged := make(map[string]SourcedRoute, len(universal)+len(project))
	for name, route := range universal {
		merged[name] = SourcedRoute{Name: name, Source: SourceUniversal, Route: route}
	}
	for name, route := range project {
		merged[name] = SourcedRoute{Name: name, Source: SourceProject, Route: route} // project overrides
	}
	out := make([]SourcedRoute, 0, len(merged))
	for _, r := range merged {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Resolve is ResolveSourced flattened into a lookup map by binary name,
// skipping intermediate slice/sort work on the LSP shim startup path.
func Resolve(projectRoot string) (map[string]Route, error) {
	universal, err := LoadUniversal()
	if err != nil {
		return nil, err
	}
	if projectRoot == "" {
		return universal, nil
	}
	project, err := LoadProject(projectRoot)
	if err != nil {
		return nil, err
	}
	for name, route := range project {
		universal[name] = route
	}
	return universal, nil
}

// AllKnownBinaryNames returns, sorted, every LSP binary name mentioned in
// the universal table and (if projectRoot is not empty) a project table -
// what `setup`/`init`/`sync` need to know to create the shims.
func AllKnownBinaryNames(projectRoot string) ([]string, error) {
	routes, err := ResolveSourced(projectRoot)
	if err != nil {
		return nil, err
	}
	names := make([]string, len(routes))
	for i, r := range routes {
		names[i] = r.Name
	}
	return names, nil
}

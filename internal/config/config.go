package config

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ProjectConfigFile is the filename looked for at a project root.
const ProjectConfigFile = ".lsp-adapter.toml"

// UniversalKeyword is the special "container" value meaning: use the
// per-project universal container (name derived deterministically from the
// project root - see internal/naming).
const UniversalKeyword = "universal"

// Route describes where a single LSP binary name should be routed.
type Route struct {
	// Container is either UniversalKeyword or a literal container name
	// (e.g. one started by the project's own compose.yaml).
	Container string
	// Mount is the path the project root is bound to *inside* the
	// container (this is "C" in the H/C/R model). May contain the
	// literal placeholder "{name}", replaced at resolution time (see
	// ResolveMount) with the project directory's own basename - so the
	// same universal container's mount path stays recognizable per
	// project (e.g. /workspace/backend) instead of every project
	// flattening to the same generic /workspace. Purely cosmetic/robustness
	// - the H/C/R translation itself works identically either way - but it
	// matters for editors that canonicalize file:// URIs from the LSP:
	// a distinct mount name is one less thing that can look ambiguous.
	Mount string
}

// ResolveMount substitutes "{name}" in Mount with projectRoot's own
// basename. A Mount with no placeholder is returned unchanged.
func (r Route) ResolveMount(projectRoot string) string {
	if !strings.Contains(r.Mount, "{name}") {
		return r.Mount
	}
	return strings.ReplaceAll(r.Mount, "{name}", filepath.Base(filepath.Clean(projectRoot)))
}

// Root holds the top-level ~/.config/lsp-adapter/config.toml settings.
type Root struct {
	OCIEngine string // "podman" (default) or "docker"
}

// Dir returns ~/.config/lsp-adapter (respecting XDG_CONFIG_HOME).
func Dir() (string, error) {
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, "lsp-adapter"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "lsp-adapter"), nil
}

// ShimsDir returns ~/.config/lsp-adapter/shims.
func ShimsDir() (string, error) {
	d, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "shims"), nil
}

// RootConfigPath returns ~/.config/lsp-adapter/config.toml.
func RootConfigPath() (string, error) {
	d, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "config.toml"), nil
}

// DefinitionsPath returns ~/.config/lsp-adapter/definitions.toml (the
// universal, machine-wide LSP routing table).
func DefinitionsPath() (string, error) {
	d, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "definitions.toml"), nil
}

// UniversalComposePath returns ~/.config/lsp-adapter/universal-compose.yaml.
func UniversalComposePath() (string, error) {
	d, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "universal-compose.yaml"), nil
}

// LoadRoot loads the top-level engine settings.
func LoadRoot() (Root, error) {
	path, err := RootConfigPath()
	if err != nil {
		return Root{}, err
	}
	doc, err := ParseFile(path)
	if os.IsNotExist(err) {
		return Root{OCIEngine: "podman"}, nil
	}
	if err != nil {
		return Root{}, err
	}
	return Root{
		OCIEngine: doc.GetDefault("", "oci_engine", "podman"),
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
//     mount = "/workspace/{name}"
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

	shorthand := make([]string, 0, len(doc[""]))
	for name := range doc[""] {
		shorthand = append(shorthand, name)
	}
	sort.Strings(shorthand) // so an error always names the same entry first
	for _, name := range shorthand {
		route, err := parseShorthand(doc[""][name])
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		out[name] = route
	}

	// Which section defined each binary name: the same name in two
	// different sections has no meaningful winner (a file has no order
	// between sections as far as this parser is concerned), so it is an
	// error rather than a coin toss.
	definedIn := map[string]string{}
	define := func(binaryName, section string, route Route) error {
		if prev, ok := definedIn[binaryName]; ok && prev != section {
			return fmt.Errorf("%q is defined in both [%s] and [%s]", binaryName, prev, section)
		}
		definedIn[binaryName] = section
		out[binaryName] = route
		return nil
	}

	for _, name := range doc.Sections() {
		if lspsRaw, ok := doc.Get(name, "lsps"); ok {
			mount, ok := doc.Get(name, "mount")
			if !ok {
				return nil, fmt.Errorf("[%s]: block form (has 'lsps') requires 'mount'", name)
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
		container, ok := doc.Get(name, "container")
		if !ok {
			return nil, fmt.Errorf(
				"[%s]: missing 'container' (for a single-binary entry) or 'lsps' (for a block of them)", name)
		}
		mount, ok := doc.Get(name, "mount")
		if !ok {
			return nil, fmt.Errorf("[%s]: missing required key 'mount'", name)
		}
		if err := define(name, name, Route{Container: container, Mount: mount}); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// parseShorthand parses the "container:mount" fast-path syntax.
func parseShorthand(value string) (Route, error) {
	parts := strings.SplitN(value, ":", 2)
	if len(parts) != 2 || parts[0] == "" || !strings.HasPrefix(parts[1], "/") {
		return Route{}, fmt.Errorf(
			`expected "container:/path/inside/container" shorthand, got %q`, value)
	}
	return Route{Container: parts[0], Mount: parts[1]}, nil
}

// LoadUniversal loads ~/.config/lsp-adapter/definitions.toml. A missing
// file is not an error - it just yields an empty table.
func LoadUniversal() (map[string]Route, error) {
	path, err := DefinitionsPath()
	if err != nil {
		return nil, err
	}
	doc, err := ParseFile(path)
	if os.IsNotExist(err) {
		return map[string]Route{}, nil
	}
	if err != nil {
		return nil, err
	}
	return routesFromDoc(doc)
}

// LoadProject loads <projectRoot>/.lsp-adapter.toml. A missing file is not
// an error - it just yields an empty table (project relies purely on the
// universal definitions).
func LoadProject(projectRoot string) (map[string]Route, error) {
	path := filepath.Join(projectRoot, ProjectConfigFile)
	doc, err := ParseFile(path)
	if os.IsNotExist(err) {
		return map[string]Route{}, nil
	}
	if err != nil {
		return nil, err
	}
	return routesFromDoc(doc)
}

// Where a resolved route was defined.
const (
	SourceProject   = "project"   // <projectRoot>/.lsp-adapter.toml
	SourceUniversal = "universal" // ~/.config/lsp-adapter/definitions.toml
)

// SourcedRoute is a Route together with its binary name and which table
// it came from - what `lsp-adapter status` needs to show, and what
// Resolve flattens into a plain lookup map.
type SourcedRoute struct {
	Name   string
	Source string // SourceProject or SourceUniversal
	Route
}

// ResolveSourced loads the universal table and layers the project-specific
// table on top of it (project entries win on a per-binary-name basis), per
// the "proje özel olan evrenseli ezer" rule, remembering where each
// surviving entry came from. The result is sorted by binary name.
func ResolveSourced(projectRoot string) ([]SourcedRoute, error) {
	universal, err := LoadUniversal()
	if err != nil {
		return nil, fmt.Errorf("loading universal definitions: %w", err)
	}
	project, err := LoadProject(projectRoot)
	if err != nil {
		return nil, fmt.Errorf("loading project definitions: %w", err)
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

// Resolve is ResolveSourced flattened into a lookup map by binary name.
func Resolve(projectRoot string) (map[string]Route, error) {
	sourced, err := ResolveSourced(projectRoot)
	if err != nil {
		return nil, err
	}
	merged := make(map[string]Route, len(sourced))
	for _, r := range sourced {
		merged[r.Name] = r.Route
	}
	return merged, nil
}

// AllKnownBinaryNames returns every LSP binary name mentioned across the
// universal table and (optionally) a project table - used by `init`/`sync`
// to know what symlinks need to exist in the shared shims dir.
func AllKnownBinaryNames(projectRoot string) ([]string, error) {
	universal, err := LoadUniversal()
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	names := make([]string, 0, len(universal))
	for name := range universal {
		if !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	if projectRoot != "" {
		project, err := LoadProject(projectRoot)
		if err != nil {
			return nil, err
		}
		for name := range project {
			if !seen[name] {
				seen[name] = true
				names = append(names, name)
			}
		}
	}
	return names, nil
}

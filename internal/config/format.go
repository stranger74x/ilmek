package config

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/stranger74x/ilmek/internal/agent"
)

// A container's formatters, next to its routes:
//
//	[my-project-dev]
//	mount = "/workspaces/my-project"
//	lsps = ["gopls"]
//	format-timeout = "10s"            # optional, default 5s
//
//	[my-project-dev.format]
//	"*.go" = ["goimports"]
//	"*.py" = ["black", "-q", "--stdin-filename", "{path}", "-"]
//	"*.ts" = [["eslint_d", "--fix-to-stdout", "--stdin"], ["prettier", "--stdin-filepath", "{path}"]]
//
// A pattern is matched against the file's name only, never its directory, as
// path.Match does (* ? [a-z]; no **). The command reads the text on its
// standard input and prints the result on its standard output; "{path}" in
// an argument is the file's path inside the container. A list of commands (an
// array of arrays) is a chain: the commands run in order, and each one gets
// the output of the one before as its input. A command that only edits a file
// in place has "{file}" in an argument instead: it is given a temporary copy
// of the text, and what the command leaves in the copy is its output. A [x.format] table
// belongs to the block-form section [x], which names the container; a
// container with formatters and no language servers says lsps = [].

// DefaultFormatTimeout is how long a formatter may run unless the container
// says otherwise (format-timeout).
const DefaultFormatTimeout = 5 * time.Second

// FormatRule says which commands format the files that Pattern matches, and
// in which container they run.
type FormatRule struct {
	Route // the container, and where the project is mounted in it

	Pattern string
	Steps   [][]string    // one command, or a chain of them; each is a non-empty argv
	Timeout time.Duration // never zero
	Source  string        // SourceProject or SourceUniversal
	Section string        // the table it was written in, [box.format], for messages
}

const formatSuffix = ".format"

// formatRulesFromDoc reads the [x.format] tables of doc.
func formatRulesFromDoc(doc Doc, source string) ([]FormatRule, error) {
	var out []FormatRule
	claimedBy := map[string]string{} // pattern -> the table that wrote it
	tables := map[string]bool{}      // containers that have a format table
	for _, name := range doc.Sections() {
		container, isFormat := strings.CutSuffix(name, formatSuffix)
		if !isFormat {
			continue
		}
		table := "[" + name + "]"
		if container == "" {
			return nil, fmt.Errorf("%s: missing container name before %q", table, formatSuffix)
		}
		tables[container] = true

		if _, ok := doc.GetValue(container, "lsps"); !ok {
			return nil, fmt.Errorf("%s: needs a section [%s] with 'mount' and 'lsps' for the container it "+
				"runs in (write lsps = [] if the container has no language servers)", table, container)
		}
		mount, ok, err := doc.GetString(container, "mount")
		if err != nil {
			return nil, fmt.Errorf("[%s]: %w", container, err)
		}
		if !ok {
			return nil, fmt.Errorf("[%s]: block form (has 'lsps') requires 'mount'", container)
		}
		if err := errors.Join(checkContainer(container), checkMount(mount)); err != nil {
			return nil, fmt.Errorf("[%s]: %w", container, err)
		}
		timeout, err := formatTimeout(doc, container)
		if err != nil {
			return nil, err
		}

		keys := doc.Keys(name)
		if len(keys) == 0 {
			return nil, fmt.Errorf("%s: has no formatters", table)
		}
		for _, rawKey := range keys {
			pattern := rawKey
			switch {
			case strings.HasPrefix(rawKey, `"`):
				if pattern, err = unquoteString(rawKey); err != nil {
					return nil, fmt.Errorf("%s: pattern %s: %w", table, rawKey, err)
				}
			case strings.HasPrefix(rawKey, `'`):
				return nil, fmt.Errorf("%s: pattern %s: single-quoted keys are not supported (use double quotes)", table, rawKey)
			}
			if err := checkPattern(pattern); err != nil {
				return nil, fmt.Errorf("%s: pattern %q: %w", table, pattern, err)
			}
			rawSteps, _, err := doc.GetArrayRaw(name, rawKey)
			if err != nil {
				return nil, fmt.Errorf("%s: %q: the command must be an array like [\"goimports\"] (or a list of them, for a chain): %w", table, pattern, err)
			}
			steps, err := parseFormatSteps(rawSteps)
			if err != nil {
				return nil, fmt.Errorf("%s: %q: %w", table, pattern, err)
			}
			if prev, ok := claimedBy[pattern]; ok {
				if prev == table {
					return nil, fmt.Errorf("%s: pattern %q is written twice", table, pattern)
				}
				return nil, fmt.Errorf("pattern %q is in both %s and %s: one pattern formats in one container",
					pattern, prev, table)
			}
			claimedBy[pattern] = table
			out = append(out, FormatRule{
				Route:   Route{Container: container, Mount: mount},
				Pattern: pattern, Steps: steps, Timeout: timeout, Source: source, Section: table,
			})
		}
	}
	// A format-timeout with nothing to apply to is a mistake worth saying.
	for _, name := range doc.Sections() {
		if _, set := doc.Get(name, "format-timeout"); set && !tables[name] {
			return nil, fmt.Errorf("[%s]: format-timeout is set, but there is no [%s%s] table", name, name, formatSuffix)
		}
	}
	return out, nil
}

// formatTimeout reads the optional format-timeout of a container's section.
func formatTimeout(doc Doc, container string) (time.Duration, error) {
	raw, ok, err := doc.GetString(container, "format-timeout")
	if err != nil {
		return 0, fmt.Errorf("[%s]: %w", container, err)
	}
	if !ok {
		return DefaultFormatTimeout, nil
	}
	d, err := time.ParseDuration(raw)
	switch {
	case err != nil || d <= 0:
		return 0, fmt.Errorf("[%s]: format-timeout %q must be a duration longer than zero, like \"5s\" or \"500ms\"", container, raw)
	case d < agent.MinRunTimeout || d > agent.MaxRunTimeout:
		// The helper in the container counts milliseconds and refuses more
		// than this: saying so here is better than every format failing.
		return 0, fmt.Errorf("[%s]: format-timeout %q must be between %v and %v", container, raw, agent.MinRunTimeout, agent.MaxRunTimeout)
	}
	return d, nil
}

// checkPattern rejects what can never be a file name pattern.
func checkPattern(p string) error {
	switch {
	case p == "":
		return errors.New("the pattern is empty")
	case strings.Contains(p, "/"):
		return errors.New("a pattern matches a file's name, not its path: no \"/\"")
	}
	if _, err := path.Match(p, ""); err != nil {
		return fmt.Errorf("not a valid pattern (%w)", err)
	}
	return nil
}

// parseFormatSteps reads what a pattern runs: one command, ["goimports"], or a
// list of commands, [["goimports"], ["gofmt", "-s"]], which is a chain. The
// first element tells which; a mixture of the two is an error, not a guess.
func parseFormatSteps(raw string) ([][]string, error) {
	var steps [][]string
	if IsArrayOfArrays(raw) {
		var err error
		if steps, err = ParseArrays(raw); err != nil {
			return nil, fmt.Errorf("the commands must be a list of arrays like [[\"goimports\"], [\"gofmt\", \"-s\"]]: %w", err)
		}
	} else {
		argv, err := ParseArray(raw)
		if err != nil {
			if mixesStringsAndArrays(raw) {
				return nil, errors.New("a command and a list of commands cannot be mixed: write either " +
					"[\"goimports\", \"-x\"] (one command) or [[\"goimports\"], [\"gofmt\", \"-s\"]] (a chain)")
			}
			return nil, fmt.Errorf("the command must be an array like [\"goimports\"] (or a list of them, for a chain): %w", err)
		}
		if len(argv) > 0 {
			steps = [][]string{argv}
		}
	}
	if len(steps) == 0 {
		return nil, errors.New("the command is empty")
	}
	for i, argv := range steps {
		where := ""
		if len(steps) > 1 {
			where = fmt.Sprintf("step %d: ", i+1)
		}
		if len(argv) == 0 || argv[0] == "" {
			return nil, fmt.Errorf("%sthe command is empty", where)
		}
		if strings.Contains(argv[0], "{file}") || strings.Contains(argv[0], "{path}") {
			return nil, fmt.Errorf("%sthe command itself cannot be {file} or {path}: placeholders belong in arguments", where)
		}
		for _, a := range argv {
			if strings.IndexByte(a, 0) >= 0 {
				return nil, fmt.Errorf("%sthe command arguments must not contain NUL bytes", where)
			}
		}
	}
	return steps, nil
}

// mixesStringsAndArrays reports whether the array raw has an array among its
// elements although it started with a string.
func mixesStringsAndArrays(raw string) bool {
	raw = strings.TrimSpace(raw)
	if len(raw) < 2 || raw[0] != '[' || raw[len(raw)-1] != ']' {
		return false
	}
	for _, p := range splitOutsideStrings(raw[1:len(raw)-1], ',') {
		if strings.HasPrefix(strings.TrimSpace(p), "[") {
			return true
		}
	}
	return false
}

// loadFormatFile reads the formatters of one config file, and checks the
// routes in it too, so that a mistake anywhere in the file is reported
// whichever way it is read.
func loadFormatFile(file, source string) ([]FormatRule, error) {
	doc, err := ParseFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	if _, err := routesFromDoc(doc); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	rules, err := formatRulesFromDoc(doc, source)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return rules, nil
}

// LoadFormatRules loads the formatters of the universal definitions and of
// the project (an empty projectRoot means no project file). A project
// formatter replaces a universal one with the very same pattern. The result
// is sorted by pattern.
func LoadFormatRules(projectRoot string) ([]FormatRule, error) {
	defs, err := DefinitionsPath()
	if err != nil {
		return nil, err
	}
	universal, err := loadFormatFile(defs, SourceUniversal)
	if err != nil {
		return nil, err
	}
	var project []FormatRule
	if projectRoot != "" {
		if project, err = loadFormatFile(filepath.Join(projectRoot, ProjectConfigFile), SourceProject); err != nil {
			return nil, err
		}
	}
	byPattern := map[string]FormatRule{}
	for _, r := range universal {
		byPattern[r.Pattern] = r
	}
	for _, r := range project {
		byPattern[r.Pattern] = r // the project wins
	}
	out := make([]FormatRule, 0, len(byPattern))
	for _, r := range byPattern {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Pattern < out[j].Pattern })
	return out, nil
}

// FormatterFor returns the rule for the file called fileName (its name, not
// its path). A name that two patterns match is an error naming both, and so
// is a name that none matches: there is no order and no "more specific"
// between patterns to guess from.
func FormatterFor(rules []FormatRule, fileName string) (FormatRule, error) {
	var hit []FormatRule
	for _, r := range rules {
		if ok, _ := path.Match(r.Pattern, fileName); ok {
			hit = append(hit, r)
		}
	}
	switch len(hit) {
	case 1:
		return hit[0], nil
	case 0:
		return FormatRule{}, &NoFormatterError{File: fileName, Rules: rules}
	}
	sort.Slice(hit, func(i, j int) bool { return hit[i].Pattern < hit[j].Pattern })
	var parts []string
	for _, r := range hit {
		parts = append(parts, fmt.Sprintf("%q in %s (%s)", r.Pattern, r.Section, r.Source))
	}
	return FormatRule{}, fmt.Errorf("%s matches more than one formatter: %s; make the patterns not overlap",
		fileName, strings.Join(parts, " and "))
}

// NoFormatterError is FormatterFor's answer when no pattern matches.
type NoFormatterError struct {
	File  string
	Rules []FormatRule
}

func (e *NoFormatterError) Error() string {
	if len(e.Rules) == 0 {
		return fmt.Sprintf("no formatter is configured for %s (there is no [container.format] table)", e.File)
	}
	patterns := make([]string, len(e.Rules))
	for i, r := range e.Rules {
		patterns[i] = fmt.Sprintf("%q", r.Pattern)
	}
	return fmt.Sprintf("no formatter is configured for %s (patterns: %s)", e.File, strings.Join(patterns, ", "))
}

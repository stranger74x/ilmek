package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/stranger74x/ilmek/internal/config"
	"github.com/stranger74x/ilmek/internal/container"
	"github.com/stranger74x/ilmek/templates"
)

// setupReferenceFiles returns the complete map of relative paths (slash-separated)
// to default contents that `ilmek setup` writes into ~/.config/ilmek/.
func setupReferenceFiles(engine string) (map[string]string, error) {
	files := map[string]string{
		"config.toml":                rootConfig(engine),
		"definitions.toml":           defaultDefinitions,
		"universal-compose.yaml":     universalCompose(engine),
		"universal-compose.git.yaml": universalComposeGit(),
	}
	err := fs.WalkDir(templates.FS, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || path == "." {
			return nil
		}
		var rel string
		switch {
		case strings.HasPrefix(path, "universal/"):
			rel = path
		case strings.Contains(path, "/"):
			rel = "templates/" + path
		default:
			return nil
		}
		data, err := templates.FS.ReadFile(path)
		if err != nil {
			return err
		}
		content := string(data)
		if engine == "docker" {
			switch rel {
			case "templates/default/project/Makefile":
				content = strings.Replace(content, "CONTAINER_ENGINE ?= podman", "CONTAINER_ENGINE ?= docker", 1)
				content = strings.Replace(content, "#   CONTAINER_ENGINE=docker", "#   CONTAINER_ENGINE=podman", 1)
			case "templates/default/project/justfile":
				content = strings.Replace(content, `env("CONTAINER_ENGINE", "podman")`, `env("CONTAINER_ENGINE", "docker")`, 1)
				content = strings.Replace(content, "#   CONTAINER_ENGINE=docker", "#   CONTAINER_ENGINE=podman", 1)
			}
		}
		files[rel] = content
		return nil
	})
	if err != nil {
		return nil, err
	}
	return files, nil
}

// writeSetupFiles writes all reference files into configDir, never overwriting
// files that already exist.
func writeSetupFiles(configDir string, files map[string]string) error {
	rels := make([]string, 0, len(files))
	for rel := range files {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	for _, rel := range rels {
		dest := filepath.Join(configDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil { //nolint:gosec // G301: config/template directories hold non-secret files
			return err
		}
		if err := writeIfMissing(dest, files[rel]); err != nil {
			return err
		}
	}
	return nil
}

type templateMeta struct {
	description string
	next        string
}

func loadTemplateMeta(tmplDir string) (templateMeta, error) {
	path := filepath.Join(tmplDir, "template.toml")
	doc, err := config.ParseFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return templateMeta{}, nil
	}
	if err != nil {
		return templateMeta{}, fmt.Errorf("init: %s: %w", path, err)
	}
	if sections := doc.Sections(); len(sections) > 0 {
		return templateMeta{}, fmt.Errorf("init: %s: unexpected section [%s]", path, sections[0])
	}
	for _, k := range doc.Keys("") {
		if k != "description" && k != "next" {
			return templateMeta{}, fmt.Errorf("init: %s: unknown key %q (expected description, next)", path, k)
		}
	}
	desc, _, err := doc.GetString("", "description")
	if err != nil {
		return templateMeta{}, fmt.Errorf("init: %s: %w", path, err)
	}
	next, _, err := doc.GetString("", "next")
	if err != nil {
		return templateMeta{}, fmt.Errorf("init: %s: %w", path, err)
	}
	return templateMeta{
		description: desc,
		next:        next,
	}, nil
}

type langPreset struct {
	name         string
	lsps         []string
	lists        map[string][]string // UPPER_KEY -> values
	listOrigKeys map[string]string   // UPPER_KEY -> original key in lang.toml
	snippets     map[string]string   // lowercase slot name -> trimmed content
	snippetFiles map[string]string   // lowercase slot name -> original filename
}

func loadLangPreset(langsDir, name string) (langPreset, error) {
	flagHint := ""
	if strings.HasPrefix(name, "-") {
		flagHint = " (place flags before language names)"
	}
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		return langPreset{}, fmt.Errorf("init: invalid language name %q%s", name, flagHint)
	}
	dir := filepath.Join(langsDir, name)
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		avail := listAvailableLangs(langsDir)
		if len(avail) > 0 {
			return langPreset{}, fmt.Errorf("init: unknown language %q (available: %s; presets live in %s)%s", name, strings.Join(avail, ", "), langsDir, flagHint)
		}
		return langPreset{}, fmt.Errorf("init: unknown language %q (no language presets found in %s; run `ilmek setup`)%s", name, langsDir, flagHint)
	}

	preset := langPreset{
		name:         name,
		lists:        map[string][]string{},
		listOrigKeys: map[string]string{},
		snippets:     map[string]string{},
		snippetFiles: map[string]string{},
	}

	tomlPath := filepath.Join(dir, "lang.toml")
	doc, err := config.ParseFile(tomlPath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return langPreset{}, fmt.Errorf("init: %s: %w", tomlPath, err)
	}
	if err == nil {
		if sections := doc.Sections(); len(sections) > 0 {
			return langPreset{}, fmt.Errorf("init: %s: unexpected section [%s]", tomlPath, sections[0])
		}
		for _, k := range doc.Keys("") {
			rawArr, _, err := doc.GetArrayRaw("", k)
			if err != nil {
				return langPreset{}, fmt.Errorf("init: %s: %s: %w", tomlPath, k, err)
			}
			vals, err := config.ParseArray(rawArr)
			if err != nil {
				return langPreset{}, fmt.Errorf("init: %s: %s: %w", tomlPath, k, err)
			}
			upper := strings.ToUpper(k)
			if upper == "LSPS" {
				preset.lsps = vals
				continue
			}
			if prev, exists := preset.listOrigKeys[upper]; exists {
				return langPreset{}, fmt.Errorf("init: %s: keys %q and %q both map to {{%s}}", tomlPath, prev, k, upper)
			}
			preset.lists[upper] = vals
			preset.listOrigKeys[upper] = k
		}
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		return langPreset{}, fmt.Errorf("init: %s: %w", dir, err)
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		fname := e.Name()
		lower := strings.ToLower(fname)
		if !strings.HasSuffix(lower, ".snippet") {
			continue
		}
		slot := strings.TrimSuffix(lower, ".snippet")
		if slot == "" {
			continue
		}
		if prev, exists := preset.snippetFiles[slot]; exists {
			return langPreset{}, fmt.Errorf("init: %s: %s and %s both map to {{SNIPPET:%s}}", dir, prev, fname, slot)
		}
		data, err := os.ReadFile(filepath.Join(dir, fname)) //nolint:gosec // G304: reading user's own language snippet from config dir
		if err != nil {
			return langPreset{}, fmt.Errorf("init: %s: %w", filepath.Join(dir, fname), err)
		}
		preset.snippetFiles[slot] = fname
		normalized := strings.ReplaceAll(string(data), "\r\n", "\n")
		preset.snippets[slot] = strings.TrimSpace(normalized)
	}

	return preset, nil
}

func listAvailableLangs(langsDir string) []string {
	entries, err := os.ReadDir(langsDir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out
}

func listAvailableTemplates(templatesDir string) []string {
	entries, err := os.ReadDir(templatesDir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		projDir := filepath.Join(templatesDir, e.Name(), "project")
		if fi, err := os.Stat(projDir); err == nil && fi.IsDir() {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out
}

func isListKeyChar(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '-'
}

func isSnippetSlotChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '.' || b == '-'
}

// expandListPlaceholders replaces {{LSPS}} and {{<UPPER_KEY>}} tokens without
// pulling in regexp.
func expandListPlaceholders(content, lspSub string, listVals map[string][]string, usedListKeys map[string]bool) string {
	if !strings.Contains(content, "{{") {
		return content
	}
	var b strings.Builder
	b.Grow(len(content))
	i := 0
	for {
		rel := strings.Index(content[i:], "{{")
		if rel < 0 {
			b.WriteString(content[i:])
			return b.String()
		}
		start := i + rel
		keyStart := start + 2
		j := keyStart
		if j < len(content) && content[j] >= 'A' && content[j] <= 'Z' {
			j++
			for j < len(content) && isListKeyChar(content[j]) {
				j++
			}
			if j+1 < len(content) && content[j] == '}' && content[j+1] == '}' {
				key := content[keyStart:j]
				usedListKeys[key] = true
				b.WriteString(content[i:start])
				if key == "LSPS" {
					b.WriteString(lspSub)
				} else if vals := listVals[key]; len(vals) > 0 {
					b.WriteByte(' ')
					b.WriteString(strings.Join(vals, " "))
				}
				i = j + 2
				continue
			}
		}
		b.WriteString(content[i : start+1])
		i = start + 1
	}
}

// parseStandaloneSnippetLine reports whether line is a standalone
// `{{SNIPPET:<slot>}}` line (optional leading/trailing spaces/tabs and CR).
func parseStandaloneSnippetLine(line string) (indent, slot string, ok bool) {
	trimmedCR := strings.TrimSuffix(line, "\r")
	lead := 0
	for lead < len(trimmedCR) && (trimmedCR[lead] == ' ' || trimmedCR[lead] == '\t') {
		lead++
	}
	const prefix = "{{SNIPPET:"
	rest := trimmedCR[lead:]
	if !strings.HasPrefix(rest, prefix) {
		return "", "", false
	}
	after := rest[len(prefix):]
	closeIdx := strings.Index(after, "}}")
	if closeIdx <= 0 {
		return "", "", false
	}
	rawSlot := after[:closeIdx]
	for i := 0; i < len(rawSlot); i++ {
		if !isSnippetSlotChar(rawSlot[i]) {
			return "", "", false
		}
	}
	trail := after[closeIdx+2:]
	for i := 0; i < len(trail); i++ {
		if trail[i] != ' ' && trail[i] != '\t' {
			return "", "", false
		}
	}
	return trimmedCR[:lead], strings.ToLower(rawSlot), true
}

// expandInlineSnippets replaces inline {{SNIPPET:<slot>}} tokens in line.
func expandInlineSnippets(line string, snippetsBySlot map[string][]string, usedSnippets map[string]bool) string {
	const prefix = "{{SNIPPET:"
	if !strings.Contains(line, prefix) {
		return line
	}
	var b strings.Builder
	b.Grow(len(line))
	i := 0
	for {
		rel := strings.Index(line[i:], prefix)
		if rel < 0 {
			b.WriteString(line[i:])
			return b.String()
		}
		start := i + rel
		slotStart := start + len(prefix)
		j := slotStart
		for j < len(line) && isSnippetSlotChar(line[j]) {
			j++
		}
		if j > slotStart && j+1 < len(line) && line[j] == '}' && line[j+1] == '}' {
			slot := strings.ToLower(line[slotStart:j])
			usedSnippets[slot] = true
			b.WriteString(line[i:start])
			b.WriteString(strings.Join(snippetsBySlot[slot], "\n\n"))
			i = j + 2
			continue
		}
		b.WriteString(line[i:slotStart])
		i = slotStart
	}
}

type templateWriteMode int

const (
	writeCreate templateWriteMode = iota
	writeAppend
	writeAppendIfExists
)

type renderedFile struct {
	content string
	mode    fs.FileMode
	write   templateWriteMode
}

func stripWriteDirective(raw string) (templateWriteMode, string) {
	first, rest, hasNL := strings.Cut(raw, "\n")
	first = strings.TrimPrefix(first, "\ufeff")
	switch strings.TrimSpace(first) {
	case "{{APPEND}}":
		if !hasNL {
			return writeAppend, ""
		}
		return writeAppend, rest
	case "{{APPEND_IF_EXISTS}}":
		if !hasNL {
			return writeAppendIfExists, ""
		}
		return writeAppendIfExists, rest
	default:
		return writeCreate, raw
	}
}

// appendBlock appends block to existing, inserting a single newline separator
// only when existing is non-empty and does not already end with '\n'.
// If existing already contains the block as contiguous whole lines (ignoring
// CRLF differences), it returns (existing, false).
func appendBlock(existing, block string) (string, bool) {
	if strings.TrimSpace(block) == "" {
		return existing, false
	}
	normExisting := strings.ReplaceAll(existing, "\r\n", "\n")
	normNeedle := strings.Trim(strings.ReplaceAll(block, "\r\n", "\n"), "\n")
	if containsLineBlock(normExisting, normNeedle) {
		return existing, false
	}
	if existing == "" {
		return block, true
	}
	if !strings.HasSuffix(existing, "\n") {
		return existing + "\n" + block, true
	}
	return existing + block, true
}

func containsLineBlock(existing, needle string) bool {
	if existing == "" || needle == "" {
		return false
	}
	existLines := strings.Split(strings.TrimSuffix(existing, "\n"), "\n")
	needleLines := strings.Split(needle, "\n")
	if len(needleLines) > len(existLines) {
		return false
	}
	for i := 0; i <= len(existLines)-len(needleLines); i++ {
		match := true
		for j := range needleLines {
			if existLines[i+j] != needleLines[j] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

// hasNonDirAncestor reports whether any existing ancestor of dest inside root
// is not a directory (for example, .git being a regular file in a git worktree
// or a dangling symlink). Symlinks to directories are treated as directories.
func hasNonDirAncestor(root, dest string) bool {
	cur := filepath.Dir(dest)
	for {
		if cur == root || cur == filepath.Dir(cur) {
			return false
		}
		if fi, err := os.Stat(cur); err == nil {
			return !fi.IsDir()
		} else if _, lerr := os.Lstat(cur); lerr == nil {
			return true
		}
		cur = filepath.Dir(cur)
	}
}

func renderProjectTemplates(projTmplDir, langsDir string, langs []string) (map[string]renderedFile, []string, error) {
	seenLang := map[string]bool{}
	seenLSP := map[string]bool{}
	seenList := map[string]map[string]bool{}
	listVals := map[string][]string{}
	snippetsBySlot := map[string][]string{}
	var lsps []string
	var presets []langPreset

	sortedLangs := make([]string, len(langs))
	copy(sortedLangs, langs)
	sort.Strings(sortedLangs)

	for _, lang := range sortedLangs {
		if seenLang[lang] {
			continue
		}
		seenLang[lang] = true
		preset, err := loadLangPreset(langsDir, lang)
		if err != nil {
			return nil, nil, err
		}
		presets = append(presets, preset)

		for _, l := range preset.lsps {
			if l != "" && !seenLSP[l] {
				seenLSP[l] = true
				lsps = append(lsps, l)
			}
		}
		for upper, vals := range preset.lists {
			if seenList[upper] == nil {
				seenList[upper] = map[string]bool{}
			}
			for _, v := range vals {
				if v != "" && !seenList[upper][v] {
					seenList[upper][v] = true
					listVals[upper] = append(listVals[upper], v)
				}
			}
		}
		for slot, body := range preset.snippets {
			if body != "" {
				snippetsBySlot[slot] = append(snippetsBySlot[slot], body)
			}
		}
	}

	for upper := range listVals {
		sort.Strings(listVals[upper])
	}

	var lspSub strings.Builder
	if len(lsps) == 0 {
		lspSub.WriteString("  # \"gopls\",\n  # \"clangd\",\n")
	} else {
		for _, l := range lsps {
			fmt.Fprintf(&lspSub, "  %q,\n", l)
		}
	}

	usedListKeys := map[string]bool{}
	usedSnippets := map[string]bool{}

	rendered := map[string]renderedFile{}
	err := filepath.WalkDir(projTmplDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(projTmplDir, path)
		if err != nil {
			return err
		}
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		mode := info.Mode().Perm()
		if mode == 0 {
			mode = 0o644
		}
		data, err := os.ReadFile(path) //nolint:gosec // G304: reading user's own project template from config dir
		if err != nil {
			return err
		}
		writeMode, body := stripWriteDirective(string(data))
		content := renderTemplateContent(body, lspSub.String(), listVals, snippetsBySlot, usedListKeys, usedSnippets)
		if writeMode != writeCreate && strings.TrimSpace(content) == "" {
			return nil
		}
		rendered[filepath.ToSlash(rel)] = renderedFile{content: content, mode: mode, write: writeMode}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}

	var warnings []string
	for _, preset := range presets {
		uppers := make([]string, 0, len(preset.listOrigKeys))
		for u := range preset.listOrigKeys {
			uppers = append(uppers, u)
		}
		sort.Strings(uppers)
		for _, u := range uppers {
			if !usedListKeys[u] {
				warnings = append(warnings, fmt.Sprintf("langs/%s/lang.toml defines %q, but no file in project/ uses {{%s}}", preset.name, preset.listOrigKeys[u], u))
			}
		}
		slots := make([]string, 0, len(preset.snippetFiles))
		for s := range preset.snippetFiles {
			slots = append(slots, s)
		}
		sort.Strings(slots)
		for _, s := range slots {
			if !usedSnippets[s] {
				warnings = append(warnings, fmt.Sprintf("langs/%s/%s is not used by any {{SNIPPET:%s}} placeholder in project/", preset.name, preset.snippetFiles[s], s))
			}
		}
	}

	return rendered, warnings, nil
}

func renderTemplateContent(
	content, lspSub string,
	listVals map[string][]string,
	snippetsBySlot map[string][]string,
	usedListKeys, usedSnippets map[string]bool,
) string {
	// 1. Expand {{LSPS}} and {{<UPPER_KEY>}} list placeholders first so that
	// literal {{...}} tokens inside snippet bodies are never re-interpreted.
	res := expandListPlaceholders(content, lspSub, listVals, usedListKeys)

	// 2. Expand {{SNIPPET:<name>}} line-by-line so standalone placeholder lines
	// preserve their leading indentation across multiline snippets and disappear
	// cleanly when no selected language provides that snippet. Normalize CRLF to
	// LF so CRLF-edited templates never produce mixed line endings with LF
	// snippets (and generated scripts/Containerfiles stay Linux-safe).
	res = strings.ReplaceAll(res, "\r\n", "\n")
	hasTrailingNewline := strings.HasSuffix(res, "\n")
	rawLines := strings.Split(strings.TrimSuffix(res, "\n"), "\n")
	outLines := make([]string, 0, len(rawLines))
	for _, line := range rawLines {
		if indent, slot, ok := parseStandaloneSnippetLine(line); ok {
			usedSnippets[slot] = true
			blocks := snippetsBySlot[slot]
			if len(blocks) == 0 {
				continue
			}
			joined := strings.Join(blocks, "\n\n")
			for _, sline := range strings.Split(joined, "\n") {
				if sline == "" {
					outLines = append(outLines, "")
				} else {
					outLines = append(outLines, indent+sline)
				}
			}
			continue
		}
		if strings.Contains(line, "{{SNIPPET:") {
			line = expandInlineSnippets(line, snippetsBySlot, usedSnippets)
		}
		outLines = append(outLines, line)
	}
	if len(outLines) == 0 {
		return ""
	}
	res = strings.Join(outLines, "\n")
	if hasTrailingNewline {
		res += "\n"
	}
	return res
}

func cmdInit(args []string) error {
	f := flag.NewFlagSet("init", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	dirFlag := f.String("project", "", "")
	var tmplLong, tmplShort string
	f.StringVar(&tmplLong, "template", "", "")
	f.StringVar(&tmplShort, "t", "", "")
	listFlag := f.Bool("list", false, "")
	diffFlag := f.Bool("diff", false, "")
	toolFlag := f.String("tool", "", "")
	toFlag := f.String("to", "", "")
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return flag.ErrHelp
		}
		return fmt.Errorf("init: %w (see `ilmek help`)", err)
	}
	var toSet bool
	f.Visit(func(fl *flag.Flag) {
		if fl.Name == "to" {
			toSet = true
		}
	})
	if toSet && strings.TrimSpace(*toFlag) == "" {
		return errors.New("init: --to directory path is empty")
	}
	if tmplLong != "" && tmplShort != "" && tmplLong != tmplShort {
		return fmt.Errorf("init: conflicting -t %q and --template %q", tmplShort, tmplLong)
	}
	tmplName := tmplLong
	if tmplName == "" {
		tmplName = tmplShort
	}
	if err := requireSetup(); err != nil {
		return err
	}

	templatesDir, err := config.TemplatesDir()
	if err != nil {
		return err
	}

	if *listFlag {
		if *diffFlag || *toolFlag != "" || *dirFlag != "" || toSet {
			return fmt.Errorf("init: --list cannot be combined with --diff, --tool, --to, or --project")
		}
		if f.NArg() > 0 {
			return fmt.Errorf("init: --list takes no language arguments (got %q)", f.Arg(0))
		}
		return printTemplateList(templatesDir, tmplName)
	}

	if toSet && (*diffFlag || *toolFlag != "" || *dirFlag != "") {
		return errors.New("init: --to cannot be combined with --diff, --tool, or --project")
	}

	if tmplName == "" {
		tmplName = config.DefaultTemplate
	}

	tmplDir, err := config.TemplateDir(tmplName)
	if err != nil {
		return fmt.Errorf("init: %w", err)
	}
	projTmplDir := filepath.Join(tmplDir, "project")
	if fi, err := os.Stat(projTmplDir); err != nil || !fi.IsDir() {
		avail := listAvailableTemplates(templatesDir)
		if len(avail) > 0 {
			return fmt.Errorf("init: unknown template %q (available: %s; templates live in %s)", tmplName, strings.Join(avail, ", "), templatesDir)
		}
		return fmt.Errorf("init: %s does not exist: run `ilmek setup` first", projTmplDir)
	}
	langsDir := filepath.Join(tmplDir, "langs")

	meta, err := loadTemplateMeta(tmplDir)
	if err != nil {
		return err
	}

	rendered, warnings, err := renderProjectTemplates(projTmplDir, langsDir, f.Args())
	if err != nil {
		return err
	}
	for _, w := range warnings {
		fmt.Fprintf(os.Stderr, "ilmek: warning: %s\n", w)
	}

	if toSet {
		return exportInitFiles(*toFlag, rendered)
	}

	targetDir := *dirFlag
	if targetDir == "" {
		targetDir, err = os.Getwd()
		if err != nil {
			return err
		}
	} else {
		targetDir, err = filepath.Abs(targetDir)
		if err != nil {
			return err
		}
		fi, err := os.Stat(targetDir)
		if err != nil {
			return fmt.Errorf("init: --project %s: %s", targetDir, describePathError(err))
		}
		if !fi.IsDir() {
			return fmt.Errorf("init: --project %s is not a directory", targetDir)
		}
	}

	hintSuffix := formatInitHintArgs(tmplName, f.Args())

	if *diffFlag || *toolFlag != "" {
		refContents, err := buildInitDiffRefs(targetDir, rendered)
		if err != nil {
			return err
		}
		exportHint := "ilmek init --to <dir>" + hintSuffix
		return diffReferenceFiles(targetDir, refContents, *toolFlag, "only in template", exportHint)
	}

	rels := make([]string, 0, len(rendered))
	for rel := range rendered {
		rels = append(rels, rel)
	}
	sort.Strings(rels)

	// All-or-nothing preflight: verify no non-append target already exists
	// (and no append target is a directory/broken symlink or blocked by a non-dir
	// ancestor) before modifying anything on disk.
	var conflicts []string
	for _, rel := range rels {
		rf := rendered[rel]
		dest := filepath.Join(targetDir, filepath.FromSlash(rel))
		if hasNonDirAncestor(targetDir, dest) {
			if rf.write != writeAppendIfExists {
				conflicts = append(conflicts, rel+" (parent is not a directory)")
			}
			continue
		}
		if _, err := os.Lstat(dest); err == nil {
			switch rf.write {
			case writeCreate:
				conflicts = append(conflicts, rel)
			case writeAppend, writeAppendIfExists:
				fi, serr := os.Stat(dest)
				switch {
				case serr != nil:
					conflicts = append(conflicts, rel+" (unreadable or broken symlink)")
				case fi.IsDir():
					conflicts = append(conflicts, rel+" (is a directory)")
				case !fi.Mode().IsRegular():
					conflicts = append(conflicts, rel+" (not a regular file)")
				}
			}
			continue
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	if len(conflicts) > 0 {
		var msg strings.Builder
		fmt.Fprintf(&msg, "init: refused because %d file(s) already exist (nothing changed):", len(conflicts))
		for _, c := range conflicts {
			fmt.Fprintf(&msg, "\n  %s", c)
		}
		fmt.Fprintf(&msg, "\n  review changes vs template: ilmek init --diff%s", hintSuffix)
		fmt.Fprintf(&msg, "\n  merge interactively:        ilmek init --tool \"nvim -d\"%s", hintSuffix)
		fmt.Fprintf(&msg, "\n  export fresh template:      ilmek init --to <dir>%s", hintSuffix)
		fmt.Fprintf(&msg, "\n  update shims:               ilmek sync")
		return errors.New(msg.String())
	}

	for _, rel := range rels {
		rf := rendered[rel]
		dest := filepath.Join(targetDir, filepath.FromSlash(rel))
		switch rf.write {
		case writeCreate:
			if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil { //nolint:gosec // G301: creating project template subdirs (e.g. dev/)
				return err
			}
			if err := os.WriteFile(dest, []byte(rf.content), rf.mode); err != nil {
				return err
			}
			fmt.Printf("wrote %s\n", rel)

		case writeAppend, writeAppendIfExists:
			existingBytes, err := os.ReadFile(dest) //nolint:gosec // G304: reading project file to append template block
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) || (rf.write == writeAppendIfExists && hasNonDirAncestor(targetDir, dest)) {
					if rf.write == writeAppendIfExists {
						fmt.Printf("skipped %s (does not exist)\n", rel)
						continue
					}
					if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil { //nolint:gosec // G301: creating project template subdirs
						return err
					}
					if err := os.WriteFile(dest, []byte(rf.content), rf.mode); err != nil {
						return err
					}
					fmt.Printf("wrote %s\n", rel)
					continue
				}
				return err
			}
			updated, changed := appendBlock(string(existingBytes), rf.content)
			if !changed {
				fmt.Printf("skipped %s (already present)\n", rel)
				continue
			}
			fi, err := os.Stat(dest)
			if err != nil {
				return err
			}
			if err := os.WriteFile(dest, []byte(updated), fi.Mode().Perm()); err != nil { //nolint:gosec // G703: dest is derived from user's own template relative path under targetDir
				return err
			}
			fmt.Printf("appended %s\n", rel)
		}
	}

	names, err := config.AllKnownBinaryNames(targetDir)
	if err != nil {
		return err
	}
	shimsDir, added, err := syncShims(names)
	if err != nil {
		return err
	}
	fmt.Printf("synced shims in %s (%d added, %d total)\n", shimsDir, added, len(names))
	if rf, ok := rendered["compose.yaml"]; ok && strings.Contains(rf.content, "./.git") {
		if _, statErr := os.Stat(filepath.Join(targetDir, ".git")); errors.Is(statErr, fs.ErrNotExist) {
			fmt.Printf("note: no .git found in %s; run 'git init' or remove the ./.git mount line in compose.yaml before 'make dev-up'\n", targetDir)
		}
	}
	warnInvalidInitContainerName(targetDir, rendered)
	if meta.next != "" {
		fmt.Printf("next: %s\n", meta.next)
	}
	return nil
}

func warnInvalidInitContainerName(targetDir string, rendered map[string]renderedFile) {
	warned := false
	if routes, err := config.LoadProject(targetDir); err == nil && len(routes) > 0 {
		routeNames := make([]string, 0, len(routes))
		for k := range routes {
			routeNames = append(routeNames, k)
		}
		sort.Strings(routeNames)
		for _, k := range routeNames {
			if _, resolveErr := routes[k].ResolveContainer(targetDir); resolveErr != nil {
				fmt.Fprintf(os.Stderr, "ilmek: warning: %v; edit [{name}-dev] in .ilmek.toml and DEV_CONTAINER in Makefile/justfile, or rename the project directory\n", resolveErr)
				warned = true
				break
			}
		}
	}
	if !warned {
		if rf, ok := rendered[config.ProjectConfigFile]; ok && strings.Contains(rf.content, "{name}") {
			if _, resolveErr := (config.Route{Container: "{name}-dev"}).ResolveContainer(targetDir); resolveErr != nil {
				fmt.Fprintf(os.Stderr, "ilmek: warning: %v; edit [{name}-dev] in .ilmek.toml and DEV_CONTAINER in Makefile/justfile, or rename the project directory\n", resolveErr)
			}
		}
	}
}

func formatInitHintArgs(tmplName string, langs []string) string {
	var b strings.Builder
	if tmplName != "" && tmplName != config.DefaultTemplate {
		b.WriteString(" -t ")
		b.WriteString(tmplName)
	}
	for _, l := range langs {
		b.WriteByte(' ')
		b.WriteString(l)
	}
	return b.String()
}

func buildInitDiffRefs(targetDir string, rendered map[string]renderedFile) (map[string]string, error) {
	refContents := make(map[string]string, len(rendered))
	for rel, rf := range rendered {
		if rf.write == writeCreate {
			refContents[rel] = rf.content
			continue
		}
		destPath := filepath.Join(targetDir, filepath.FromSlash(rel))
		existingBytes, err := os.ReadFile(destPath) //nolint:gosec // G304: reading project file to compute append diff
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) || (rf.write == writeAppendIfExists && hasNonDirAncestor(targetDir, destPath)) {
				if rf.write == writeAppendIfExists {
					continue
				}
				refContents[rel] = rf.content
				continue
			}
			return nil, err
		}
		combined, _ := appendBlock(string(existingBytes), rf.content)
		refContents[rel] = combined
	}
	return refContents, nil
}

func exportInitFiles(targetDir string, rendered map[string]renderedFile) error {
	absTarget, err := filepath.Abs(targetDir)
	if err != nil {
		return err
	}
	if fi, err := os.Stat(absTarget); err == nil {
		if !fi.IsDir() {
			return fmt.Errorf("init: --to %s: not a directory", absTarget)
		}
		entries, err := os.ReadDir(absTarget)
		if err != nil {
			return fmt.Errorf("init: --to %s: %w", absTarget, err)
		}
		if len(entries) > 0 {
			return fmt.Errorf("init: --to %s: directory is not empty (pass a new or empty directory)", absTarget)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("init: --to %s: %w", absTarget, err)
	}

	if err := os.MkdirAll(absTarget, 0o755); err != nil { //nolint:gosec // G301: exported template dir holds non-secret files
		return err
	}
	rels := make([]string, 0, len(rendered))
	for rel := range rendered {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	for _, rel := range rels {
		rf := rendered[rel]
		dest := filepath.Join(absTarget, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil { //nolint:gosec // G301: exported template subdirs hold non-secret files
			return err
		}
		if err := os.WriteFile(dest, []byte(rf.content), rf.mode); err != nil {
			return err
		}
	}
	fmt.Printf("exported %d file(s) to %s\n", len(rels), absTarget)
	return nil
}

func printTemplateList(templatesDir, only string) error {
	avail := listAvailableTemplates(templatesDir)
	if only != "" {
		if _, err := config.TemplateDir(only); err != nil {
			return fmt.Errorf("init: %w", err)
		}
		found := false
		for _, name := range avail {
			if name == only {
				found = true
				break
			}
		}
		if !found {
			if len(avail) > 0 {
				return fmt.Errorf("init: unknown template %q (available: %s; templates live in %s)", only, strings.Join(avail, ", "), templatesDir)
			}
			return fmt.Errorf("init: no templates found in %s (run `ilmek setup`)", templatesDir)
		}
		avail = []string{only}
	}
	if len(avail) == 0 {
		fmt.Printf("no templates found in %s (run `ilmek setup`)\n", templatesDir)
		return nil
	}
	for i, name := range avail {
		if i > 0 {
			fmt.Println()
		}
		tmplDir := filepath.Join(templatesDir, name)
		meta, err := loadTemplateMeta(tmplDir)
		if err != nil {
			if only != "" {
				return err
			}
			fmt.Printf("%s — (invalid template.toml: %v)\n", name, err)
			continue
		}
		if meta.description != "" {
			fmt.Printf("%s — %s\n", name, meta.description)
		} else {
			fmt.Println(name)
		}
		langs := listAvailableLangs(filepath.Join(tmplDir, "langs"))
		if len(langs) > 0 {
			fmt.Printf("  langs: %s\n", strings.Join(langs, ", "))
		} else {
			fmt.Println("  langs: (none)")
		}
	}
	return nil
}

// ensureUniversalImage builds the default universal image from
// ~/.config/ilmek/universal/Containerfile if that file exists and
// universal-compose.yaml still references the local universal image.
func ensureUniversalImage(engine container.Engine, composePath string) error {
	cfPath, err := config.UniversalContainerfilePath()
	if err != nil {
		return err
	}
	if _, err := os.Stat(cfPath); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	composeData, err := os.ReadFile(composePath) //nolint:gosec // G304: reading user's own universal-compose.yaml
	if err != nil {
		return err
	}
	if !composeReferencesUniversalImage(string(composeData)) {
		return nil
	}
	return engine.EnsureImage(container.DefaultUniversalImage, container.UniversalRecipeLabel, cfPath)
}

// composeReferencesUniversalImage reports whether any non-comment line in
// universal-compose.yaml references ILMEK_UNIVERSAL_IMAGE or DefaultUniversalImage.
// Ignoring comments ensures that editing `image:` to a custom image skips
// auto-build even when the default header comments are left intact.
func composeReferencesUniversalImage(composeText string) bool {
	for _, line := range strings.Split(composeText, "\n") {
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = line[:i]
		}
		if strings.Contains(line, "ILMEK_UNIVERSAL_IMAGE") || strings.Contains(line, container.DefaultUniversalImage) {
			return true
		}
	}
	return false
}

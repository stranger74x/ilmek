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

// extractEmbeddedTemplates writes the default universal Containerfile and
// project/language templates from the embedded FS into configDir, never
// overwriting files that already exist.
func extractEmbeddedTemplates(configDir string) error {
	return fs.WalkDir(templates.FS, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || path == "." {
			return nil
		}
		var dest string
		switch {
		case strings.HasPrefix(path, "universal/"):
			dest = filepath.Join(configDir, filepath.FromSlash(path))
		case strings.HasPrefix(path, "project/"), strings.HasPrefix(path, "langs/"):
			dest = filepath.Join(configDir, "templates", filepath.FromSlash(path))
		default:
			return nil
		}
		data, err := templates.FS.ReadFile(path)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil { //nolint:gosec // G301: template directories hold non-secret config templates
			return err
		}
		return writeIfMissing(dest, string(data))
	})
}

type langPreset struct {
	packages []string
	lsps     []string
	snippet  string
}

func loadLangPreset(langsDir, name string) (langPreset, error) {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		return langPreset{}, fmt.Errorf("init: invalid language name %q", name)
	}
	dir := filepath.Join(langsDir, name)
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		avail := listAvailableLangs(langsDir)
		if len(avail) > 0 {
			return langPreset{}, fmt.Errorf("init: unknown language %q (available: %s; presets live in %s)", name, strings.Join(avail, ", "), langsDir)
		}
		return langPreset{}, fmt.Errorf("init: unknown language %q (no language presets found in %s; run `ilmek setup`)", name, langsDir)
	}

	var preset langPreset
	tomlPath := filepath.Join(dir, "lang.toml")
	doc, err := config.ParseFile(tomlPath)
	if err != nil {
		return langPreset{}, fmt.Errorf("init: %s: %w", tomlPath, err)
	}
	if sections := doc.Sections(); len(sections) > 0 {
		return langPreset{}, fmt.Errorf("init: %s: unexpected section [%s]", tomlPath, sections[0])
	}
	for k := range doc[""] {
		if k != "packages" && k != "lsps" {
			return langPreset{}, fmt.Errorf("init: %s: unknown key %q (expected packages, lsps)", tomlPath, k)
		}
	}
	if raw, ok := doc.Get("", "packages"); ok {
		pkgs, err := config.ParseArray(raw)
		if err != nil {
			return langPreset{}, fmt.Errorf("init: %s: packages: %w", tomlPath, err)
		}
		preset.packages = pkgs
	}
	if raw, ok := doc.Get("", "lsps"); ok {
		lsps, err := config.ParseArray(raw)
		if err != nil {
			return langPreset{}, fmt.Errorf("init: %s: lsps: %w", tomlPath, err)
		}
		preset.lsps = lsps
	}

	snippetPath := filepath.Join(dir, "Containerfile.snippet")
	data, err := os.ReadFile(snippetPath) //nolint:gosec // G304: reading user's own language snippet from config dir
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return langPreset{}, fmt.Errorf("init: %s: %w", snippetPath, err)
	}
	preset.snippet = strings.TrimSpace(string(data))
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

func cmdInit(args []string) error {
	f := flag.NewFlagSet("init", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	dirFlag := f.String("project", "", "")
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return flag.ErrHelp
		}
		return fmt.Errorf("init: %w (see `ilmek help`)", err)
	}
	if err := requireSetup(); err != nil {
		return err
	}

	targetDir := *dirFlag
	if targetDir == "" {
		var err error
		targetDir, err = os.Getwd()
		if err != nil {
			return err
		}
	} else {
		var err error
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

	projTmplDir, err := config.ProjectTemplatesDir()
	if err != nil {
		return err
	}
	if fi, err := os.Stat(projTmplDir); err != nil || !fi.IsDir() {
		return fmt.Errorf("init: %s does not exist: run `ilmek setup` first", projTmplDir)
	}
	langsDir, err := config.LangTemplatesDir()
	if err != nil {
		return err
	}

	seenLang := map[string]bool{}
	seenPkg := map[string]bool{}
	seenLSP := map[string]bool{}
	var packages []string
	var lsps []string
	var snippets []string

	for _, lang := range f.Args() {
		if seenLang[lang] {
			continue
		}
		seenLang[lang] = true
		preset, err := loadLangPreset(langsDir, lang)
		if err != nil {
			return err
		}
		for _, p := range preset.packages {
			if p != "" && !seenPkg[p] {
				seenPkg[p] = true
				packages = append(packages, p)
			}
		}
		for _, l := range preset.lsps {
			if l != "" && !seenLSP[l] {
				seenLSP[l] = true
				lsps = append(lsps, l)
			}
		}
		if preset.snippet != "" {
			snippets = append(snippets, preset.snippet)
		}
	}
	sort.Strings(packages)

	pkgSub := ""
	if len(packages) > 0 {
		pkgSub = " " + strings.Join(packages, " ")
	}
	snippetSub := "# Add your toolchain and language servers here.\n"
	if len(snippets) > 0 {
		snippetSub = strings.Join(snippets, "\n\n") + "\n"
	}
	var lspSub strings.Builder
	if len(lsps) == 0 {
		lspSub.WriteString("  # \"gopls\",\n  # \"clangd\",\n")
	} else {
		for _, l := range lsps {
			fmt.Fprintf(&lspSub, "  %q,\n", l)
		}
	}

	err = filepath.WalkDir(projTmplDir, func(path string, d fs.DirEntry, walkErr error) error {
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
		dest := filepath.Join(targetDir, rel)
		if _, err := os.Lstat(dest); err == nil {
			fmt.Printf("skipped %s (already exists)\n", rel)
			return nil
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		data, err := os.ReadFile(path) //nolint:gosec // G304: reading user's own project template from config dir
		if err != nil {
			return err
		}
		content := string(data)
		content = strings.ReplaceAll(content, "{{PACKAGES}}", pkgSub)
		content = strings.ReplaceAll(content, "{{SNIPPETS}}", snippetSub)
		content = strings.ReplaceAll(content, "{{LSPS}}", lspSub.String())

		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil { //nolint:gosec // G301: creating project template subdirs (e.g. dev/)
			return err
		}
		if err := os.WriteFile(dest, []byte(content), 0o644); err != nil { //nolint:gosec // G306: writing project files
			return err
		}
		fmt.Printf("wrote %s\n", rel)
		return nil
	})
	if err != nil {
		return err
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
	fmt.Println("next: `make dev-up` (or `just dev-up`), then `ilmek run <editor>`")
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

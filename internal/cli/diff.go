package cli

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// diffReferenceFiles writes reference files (relPath -> content) into a temp
// directory and compares each one against destDir. When tool (or ILMEK_DIFF_TOOL)
// is set, it launches that tool interactively for each differing file as
// `<tool> <destFile> <refFile>` so the user can selectively merge changes.
// Otherwise it prints a unified diff to stdout.
//
// Files present in refFiles but absent in destDir are summarized at the end as
// "not present locally (<missingLabel>, N file(s))" with a tip to export via
// exportHint (e.g. `ilmek setup --to <dir>` or `ilmek init --to <dir>`).
func diffReferenceFiles(destDir string, refFiles map[string]string, tool, missingLabel, exportHint string) error {
	if tool == "" {
		tool = strings.TrimSpace(os.Getenv("ILMEK_DIFF_TOOL"))
	}
	var tmpDir string
	defer func() {
		if tmpDir != "" {
			_ = os.RemoveAll(tmpDir)
		}
	}()

	rels := make([]string, 0, len(refFiles))
	for rel := range refFiles {
		rels = append(rels, rel)
	}
	sort.Strings(rels)

	var (
		diffBin   string
		gitBin    string
		lookedUp  bool
		diffCount int
		missing   []string
	)
	for _, rel := range rels {
		refContent := refFiles[rel]
		destPath := filepath.Join(destDir, filepath.FromSlash(rel))
		if fi, statErr := os.Stat(destPath); statErr == nil && fi.IsDir() {
			fmt.Printf("differs: %s (local path is a directory, reference is a file)\n", rel)
			diffCount++
			continue
		}
		destBytes, err := os.ReadFile(destPath) //nolint:gosec // G304: reading user's own config/project file to diff against reference
		if errors.Is(err, fs.ErrNotExist) {
			missing = append(missing, rel)
			continue
		}
		if err != nil {
			return err
		}
		if bytes.Equal(destBytes, []byte(refContent)) {
			continue
		}
		diffCount++

		if tmpDir == "" {
			tmpDir, err = os.MkdirTemp("", "ilmek-diff-*")
			if err != nil {
				return err
			}
		}

		refPath := filepath.Join(tmpDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(refPath), 0o755); err != nil { //nolint:gosec // G301: temp dir for non-secret template diff
			return err
		}
		if err := os.WriteFile(refPath, []byte(refContent), 0o644); err != nil { //nolint:gosec // G306: temp reference file for diff
			return err
		}

		if tool != "" {
			fmt.Printf("=== %s ===\n", rel)
			if err := runDiffTool(tool, destPath, refPath); err != nil {
				return err
			}
			continue
		}
		if !lookedUp {
			diffBin, _ = exec.LookPath("diff")
			if diffBin == "" {
				gitBin, _ = exec.LookPath("git")
			}
			lookedUp = true
		}
		if err := printUnifiedDiff(diffBin, gitBin, destPath, refPath, rel); err != nil {
			return err
		}
	}

	if len(missing) > 0 {
		if diffCount > 0 {
			fmt.Println()
		}
		fmt.Printf("not present locally (%s, %d file(s)):\n", missingLabel, len(missing))
		for _, rel := range missing {
			fmt.Printf("  %s\n", rel)
		}
		if exportHint != "" {
			fmt.Printf("  (tip: use `%s` to export fresh files without modifying this directory)\n", exportHint)
		}
	}

	if diffCount == 0 && len(missing) == 0 {
		fmt.Println("up to date (no differences)")
		return nil
	}
	if tool == "" && diffCount > 0 {
		fmt.Printf("\n%d file(s) differ (tip: use --tool <cmd> or ILMEK_DIFF_TOOL, e.g. --tool \"nvim -d\", to merge selectively)\n", diffCount)
	}
	return nil
}

func runDiffTool(tool, destPath, refPath string) error {
	parts, err := splitCommand(tool)
	if err != nil {
		return fmt.Errorf("diff tool %q: %w", tool, err)
	}
	if len(parts) == 0 {
		return errors.New("diff tool command is empty")
	}
	argv := append(parts[1:], destPath, refPath)
	cmd := exec.Command(parts[0], argv...) //nolint:gosec // G204: running the user's own diff tool is the point of --tool
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		// Many diff tools (diff, git diff) exit 1 when files differ; only surface
		// exec errors or exit codes > 1 as failures.
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 1 {
			return nil
		}
		return fmt.Errorf("diff tool %q failed: %w", tool, err)
	}
	return nil
}

// splitCommand splits a shell-style command string (like `--tool` or
// `help_pager`) into argv tokens, honoring single and double quotes so paths
// with spaces (e.g. `"C:\Program Files\...\code.exe" --diff`) and quoted flags
// (e.g. `nvim -c 'set diffopt+=vertical' -d`) work cleanly.
func splitCommand(s string) ([]string, error) {
	var (
		args    []string
		cur     strings.Builder
		inToken bool
		quote   byte
	)
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			} else if quote == '"' && c == '\\' && i+1 < len(s) && (s[i+1] == '"' || s[i+1] == '\\') {
				i++
				cur.WriteByte(s[i])
			} else {
				cur.WriteByte(c)
			}
		case c == '\'' || c == '"':
			quote = c
			inToken = true
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			if inToken {
				args = append(args, cur.String())
				cur.Reset()
				inToken = false
			}
		default:
			cur.WriteByte(c)
			inToken = true
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("unterminated %c quote", quote)
	}
	if inToken {
		args = append(args, cur.String())
	}
	return args, nil
}

func printUnifiedDiff(diffBin, gitBin, destPath, refPath, rel string) error {
	if diffBin != "" {
		cmd := exec.Command(diffBin, "-u", "-L", rel+" (yours)", "-L", rel+" (reference)", destPath, refPath) //nolint:gosec // G204: invoking system diff
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		err := cmd.Run()
		var ee *exec.ExitError
		if err == nil || (errors.As(err, &ee) && ee.ExitCode() == 1) {
			return nil
		}
		return err
	}
	if gitBin != "" {
		cmd := exec.Command(gitBin, "--no-pager", "diff", "--no-index", "--", destPath, refPath) //nolint:gosec // G204: invoking git diff
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		err := cmd.Run()
		var ee *exec.ExitError
		if err == nil || (errors.As(err, &ee) && ee.ExitCode() == 1) {
			return nil
		}
		return err
	}
	// Fallback when neither diff nor git is on PATH.
	fmt.Printf("differs: %s (install `diff` or `git`, or pass --tool <cmd> to inspect)\n", rel)
	return nil
}

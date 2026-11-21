package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The documentation is several files that point at each other, and comments in
// the code point at them too. A file that is renamed, or a heading that is
// reworded, leaves a pointer that leads nowhere and nothing notices. These tests
// follow every pointer.

// trackedFiles lists the files of the repository (what git knows, plus new files
// that are not ignored), so that a build or a scratch file does not count.
func trackedFiles(t *testing.T) []string {
	t.Helper()
	out, err := exec.Command("git", "ls-files", "--cached", "--others", "--exclude-standard").Output()
	if err != nil {
		t.Skipf("git is not usable here: %v", err)
	}
	return strings.Fields(string(out))
}

// anchorsOf returns the anchors of the headings of a Markdown file, written the
// way GitHub writes them: lower case, punctuation dropped, spaces become hyphens.
func anchorsOf(t *testing.T, path string) map[string]bool {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	anchors := map[string]bool{}
	inCode := false
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "```") {
			inCode = !inCode
		}
		m := regexp.MustCompile(`^#{1,6}\s+(.*?)\s*$`).FindStringSubmatch(line)
		if inCode || m == nil {
			continue
		}
		title := strings.ToLower(strings.ReplaceAll(m[1], "`", ""))
		title = regexp.MustCompile(`[^a-z0-9 _-]`).ReplaceAllString(title, "")
		anchors[strings.ReplaceAll(title, " ", "-")] = true
	}
	return anchors
}

func TestMarkdownLinksPointAtSomethingThatExists(t *testing.T) {
	link := regexp.MustCompile(`\]\(([^)\s]*)\)`)
	for _, file := range trackedFiles(t) {
		if !strings.HasSuffix(file, ".md") {
			continue
		}
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range link.FindAllStringSubmatch(string(data), -1) {
			target := m[1]
			if strings.Contains(target, "://") || strings.HasPrefix(target, "mailto:") {
				continue
			}
			path, anchor, _ := strings.Cut(target, "#")
			dest := file
			if path != "" {
				dest = filepath.Join(filepath.Dir(file), path)
			}
			if _, err := os.Stat(dest); err != nil {
				t.Errorf("%s links to %s, which does not exist", file, target)
				continue
			}
			if anchor != "" && strings.HasSuffix(dest, ".md") && !anchorsOf(t, dest)[anchor] {
				t.Errorf("%s links to %s, but %s has no heading for #%s", file, target, dest, anchor)
			}
		}
	}
}

// Code, the Makefile and the compose files mention documents by path
// ("see docs/formatting.md"). The path must exist.
func TestFilesMentionedByPathExist(t *testing.T) {
	mention := regexp.MustCompile(`docs/[a-z][a-z-]*\.md`)
	for _, file := range trackedFiles(t) {
		if strings.HasSuffix(file, ".md") || file == "docs_test.go" {
			continue
		}
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		for _, name := range mention.FindAllString(string(data), -1) {
			if _, err := os.Stat(name); err != nil {
				t.Errorf("%s mentions %s, which does not exist", file, name)
			}
		}
	}
}

// Every page of docs/ is reachable from the README, so none is forgotten.
func TestEveryDocIsListedInTheReadme(t *testing.T) {
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	pages, err := filepath.Glob("docs/*.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, page := range pages {
		if !strings.Contains(string(readme), "("+page+")") {
			t.Errorf("README.md does not link to %s", page)
		}
	}
}

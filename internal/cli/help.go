package cli

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/stranger74x/ilmek/docs"
	"github.com/stranger74x/ilmek/internal/config"
	"github.com/stranger74x/ilmek/templates"
)

type helpTopic struct {
	name string
	load func() (string, error)
}

func docFileLoader(filename string) func() (string, error) {
	return func() (string, error) {
		data, err := docs.FS.ReadFile(filename)
		if err != nil {
			return "", err
		}
		return string(data), nil
	}
}

var helpTopics = []helpTopic{
	{name: "configuration", load: docFileLoader("configuration.md")},
	{name: "templates", load: func() (string, error) { return templates.ReadmeMD, nil }},
	{name: "projects", load: docFileLoader("projects.md")},
	{name: "formatting", load: docFileLoader("formatting.md")},
	{name: "install", load: docFileLoader("install.md")},
	{name: "paths", load: docFileLoader("paths.md")},
	{name: "agent", load: docFileLoader("agent.md")},
	{name: "shutdown", load: docFileLoader("shutdown.md")},
	{name: "debugging", load: docFileLoader("debugging.md")},
	{name: "limits", load: docFileLoader("limits.md")},
}

func helpTopicNames() []string {
	names := make([]string, len(helpTopics))
	for i, t := range helpTopics {
		names[i] = t.name
	}
	return names
}

func findHelpTopic(raw string) (helpTopic, bool) {
	key := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(raw), ".md"))
	for _, t := range helpTopics {
		if t.name == key {
			return t, true
		}
	}
	return helpTopic{}, false
}

// isStdoutTerminal is overridable in tests to verify TTY pager behavior.
var isStdoutTerminal = defaultIsStdoutTerminal

func defaultIsStdoutTerminal() bool {
	fi, err := os.Stdout.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}

func resolveHelpPager() string {
	if env, ok := os.LookupEnv("ILMEK_PAGER"); ok {
		return strings.TrimSpace(env)
	}
	root, err := config.LoadRoot()
	if err != nil {
		return ""
	}
	return root.HelpPager
}

func cmdHelp(args []string) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		printUsage(os.Stdout)
		return nil
	}
	if len(args) > 1 {
		return fmt.Errorf("help: expected at most one topic (got %q; see `ilmek help`)", args[1])
	}
	topic, ok := findHelpTopic(args[0])
	if !ok {
		return fmt.Errorf("help: unknown topic %q (available: %s)", args[0], strings.Join(helpTopicNames(), ", "))
	}
	content, err := topic.load()
	if err != nil {
		return fmt.Errorf("help: %w", err)
	}
	if pager := resolveHelpPager(); pager != "" && isStdoutTerminal() {
		return displayHelpInPager(pager, topic.name, content)
	}
	_, err = fmt.Fprint(os.Stdout, content)
	return err
}

func displayHelpInPager(pager, topicName, content string) error {
	parts := strings.Fields(pager)
	if len(parts) == 0 {
		return errors.New("help: pager command is empty")
	}
	tmpDir, err := os.MkdirTemp("", "ilmek-help-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)

	docPath := filepath.Join(tmpDir, topicName+".md")
	if err := os.WriteFile(docPath, []byte(content), 0o600); err != nil {
		return err
	}
	argv := append(parts[1:], docPath)
	cmd := exec.Command(parts[0], argv...) //nolint:gosec // G204: running the user's configured help pager is the point of ILMEK_PAGER/help_pager
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("help: pager %q failed: %w", pager, err)
	}
	return nil
}

package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/stranger74x/ilmek/docs"
	"github.com/stranger74x/ilmek/internal/config"
	"github.com/stranger74x/ilmek/templates"
)

type helpTopic struct {
	name    string
	summary string
	load    func() (string, error)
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
	{name: "index", summary: "mental model and offline documentation map", load: docFileLoader("index.md")},
	{name: "philosophy", summary: "why ilmek keeps the human on the host and containers lean", load: docFileLoader("philosophy.md")},
	{name: "quickstart", summary: "step-by-step guide from install to working LSP", load: docFileLoader("quickstart.md")},
	{name: "install", summary: "binaries, platforms, Docker/compose, shell completions, building", load: docFileLoader("install.md")},
	{name: "editors", summary: "generic LSP model, Helix, Zed, VS Code, Neovim, Emacs, and Kate", load: docFileLoader("editors.md")},
	{name: "multi-container", summary: "routing multiple containers, Compose profiles, and subprojects", load: docFileLoader("multi-container.md")},
	{name: "templates", summary: "universal Containerfile, project templates, and language presets", load: func() (string, error) { return templates.ReadmeMD, nil }},
	{name: "configuration", summary: "config.toml, definitions.toml, .ilmek.toml, and validation", load: docFileLoader("configuration.md")},
	{name: "projects", summary: "project root discovery and multi-project editors", load: docFileLoader("projects.md")},
	{name: "formatting", summary: "containerized formatters via ilmek format-lsp", load: docFileLoader("formatting.md")},
	{name: "paths", summary: "bidirectional URI translation and initialize rewriting", load: docFileLoader("paths.md")},
	{name: "agent", summary: "embedded in-container agent and file cache", load: docFileLoader("agent.md")},
	{name: "broker", summary: "opt-in host-side Unix socket broker for sandboxed editors", load: docFileLoader("broker.md")},
	{name: "shutdown", summary: "process lifecycle and clean teardown", load: docFileLoader("shutdown.md")},
	{name: "debugging", summary: "troubleshooting, ilmek doctor, and ILMEK_DEBUG traces", load: docFileLoader("debugging.md")},
	{name: "limits", summary: "scope boundaries and what ilmek does not do", load: docFileLoader("limits.md")},
}

// commandHelpHints maps CLI subcommand names to the most relevant embedded doc
// topic so `ilmek help <subcommand>` gives a helpful pointer instead of a bare
// unknown-topic error.
var commandHelpHints = map[string]string{
	"setup":      "configuration",
	"init":       "templates",
	"sync":       "configuration",
	"up":         "templates",
	"down":       "shutdown",
	"status":     "projects",
	"doctor":     "debugging",
	"run":        "editors",
	"clean":      "agent",
	"version":    "install",
	"format-lsp": "formatting",
	"completion": "install",
	"help":       "index",
}

func printHelpTopics(w io.Writer) {
	fmt.Fprintln(w, "\nHelp topics (`ilmek help <TOPIC>`):")
	for _, t := range helpTopics {
		fmt.Fprintf(w, "  %-16s %s\n", t.name, t.summary)
	}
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
		if hint, isCmd := commandHelpHints[strings.ToLower(strings.TrimSpace(args[0]))]; isCmd {
			return fmt.Errorf("help: %q is a command, not a doc topic (run `ilmek help` for command usage, or `ilmek help %s`)", args[0], hint)
		}
		return fmt.Errorf("help: unknown topic %q (available: %s)", args[0], strings.Join(helpTopicNames(), ", "))
	}
	content, err := topic.load()
	if err != nil {
		return fmt.Errorf("help: %w", err)
	}
	if isStdoutTerminal() {
		if pager := resolveHelpPager(); pager != "" {
			return displayHelpInPager(pager, topic.name, content)
		}
	}
	_, err = fmt.Fprint(os.Stdout, content)
	return err
}

func displayHelpInPager(pager, topicName, content string) error {
	parts, err := splitCommand(pager)
	if err != nil {
		return fmt.Errorf("help: pager %q: %w", pager, err)
	}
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

// Package cli implements ilmek's own command surface (setup, init, sync,
// up, down, status, doctor, run, clean, broker, format-lsp, completion,
// version, help) - everything that happens when
// the binary is invoked as "ilmek" rather than under one of its
// symlinked LSP names. On purpose this package never automatically starts
// or stops project-specific containers: only the universal environment
// gets a managed lifecycle (up/down); a project's own compose.yaml is
// entirely its own business.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"text/tabwriter"

	"github.com/stranger74x/ilmek/internal/agent"
	"github.com/stranger74x/ilmek/internal/config"
	"github.com/stranger74x/ilmek/internal/container"
	"github.com/stranger74x/ilmek/internal/fmtlsp"
	"github.com/stranger74x/ilmek/internal/matcache"
	"github.com/stranger74x/ilmek/internal/naming"
	"github.com/stranger74x/ilmek/internal/project"
)

func Run(args []string) int {
	if len(args) == 0 {
		printUsage(os.Stderr)
		return 1
	}
	cmd, rest := args[0], args[1:]
	var err error
	switch cmd {
	case "setup":
		err = cmdSetup(rest)
	case "init":
		err = cmdInit(rest)
	case "sync":
		err = cmdSync(rest)
	case "up":
		err = cmdUp(rest)
	case "down":
		err = cmdDown(rest)
	case "status":
		err = cmdStatus(rest)
	case "doctor":
		err = cmdDoctor(rest)
	case "run":
		err = cmdRun(rest) // on success this never returns (execve)
	case "clean":
		err = cmdClean(rest)
	case "broker":
		err = cmdBroker(rest)
	case "format-lsp":
		return fmtlsp.Main(rest) // an editor starts it and talks LSP on stdio
	case "completion":
		err = cmdCompletion(rest)
	case "__complete":
		cmdComplete(rest)
		return 0
	case "version", "-v", "--version":
		err = cmdVersion(rest)
	case "help":
		err = cmdHelp(rest)
	case "-h", "--help":
		printUsage(os.Stdout) // asked for, so on stdout: `ilmek help | grep run` works
		return 0
	default:
		fmt.Fprintf(os.Stderr, "ilmek: unknown command %q\n\n", cmd)
		printUsage(os.Stderr)
		return 1
	}
	if errors.Is(err, flag.ErrHelp) {
		printUsage(os.Stdout)
		return 0
	}
	if cmd != "version" && cmd != "-v" && cmd != "--version" && cmd != "run" && cmd != "help" && cmd != "completion" && cmd != "__complete" && cmd != "broker" {
		warnIfNoEmbeddedAgents()
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "ilmek: %v\n", err)
		return 1
	}
	return 0
}

func warnIfNoEmbeddedAgents() {
	if !agent.HasEmbedded() {
		fmt.Fprintf(os.Stderr, "ilmek: warning: %v\n", agent.ErrNoEmbeddedAgent)
	}
}

func printUsage(w io.Writer) {
	fmt.Fprint(w, `ilmek - transparent container-exec LSP bridge

Usage:
  ilmek setup   [--engine podman|docker] [--diff] [--tool CMD] [--to DIR] [SCOPE...]
                                      bootstrap ~/.config/ilmek, default config, templates and shims
                                      (no-op if already set up; --diff/--tool compare against binary defaults;
                                      --to DIR exports fresh defaults; SCOPE: core, templates, or relative path)
  ilmek init    [--project DIR] [-t|--template NAME] [--list] [--diff] [--tool CMD] [--to DIR] [LANG...]
                                      initialize a project from ~/.config/ilmek/templates/<NAME>
                                      (default: "default") and sync shims (e.g. "ilmek init go python";
                                      refuses if any non-append file already exists; --to DIR exports rendered files)
  ilmek sync    [--project DIR]       create any shim missing for the declared LSPs
                                      (run after editing definitions.toml or .ilmek.toml)
  ilmek up      [--project DIR]       start the universal container for a project
  ilmek down    [--project DIR]       stop the universal container for a project
  ilmek status  [--project DIR] [-a|--all] [--json]
                                      show the universal container, the project's own
                                      routes and formatters (or why they cannot be read);
                                      -a/--all adds the universal ones, --json prints JSON
  ilmek doctor  [--project DIR]       check engine, compose, config, shims, universal image,
                                      and whether routed binaries exist in running containers
  ilmek run     [--] CMD [ARGS...]    exec CMD (your editor) with the shims first on PATH
  ilmek clean                         remove the cache of out-of-project files
                                      (<tempdir>/ilmek-cache, e.g. /tmp/ilmek-cache) - the only state ilmek keeps
  ilmek broker  [--socket PATH] [--engine podman|docker]
                                      run the host-side Unix socket broker for sandboxed editors
  ilmek version                       print the build this binary was made from
  ilmek format-lsp                    a language server for the editor to start, that formats
                                      files with the commands in the project's config
  ilmek completion bash|zsh|fish|powershell
                                      print shell completion script (completes commands, flags,
                                      templates, languages, and help topics)
  ilmek help    [TOPIC]               show this usage, or read an embedded doc topic
`)
	printHelpTopics(w)
}

// commandFlags is the flag set of one subcommand: always --project, plus
// whatever the command registers on it before calling parse.
type commandFlags struct {
	*flag.FlagSet
	project string
}

func newFlags(cmd string) *commandFlags {
	f := &commandFlags{FlagSet: flag.NewFlagSet(cmd, flag.ContinueOnError)}
	f.SetOutput(io.Discard) // errors are reported once, by Run
	f.StringVar(&f.project, "project", "", "")
	return f
}

// parse reads args and returns the absolute project root (--project DIR or
// --project=DIR; the current directory by default). Flags are only
// recognized up to the first argument that is not one, or a "--": what
// follows is left in Args(). For `run` that is the editor command, so a
// "--project" after it belongs to the editor and is passed on untouched.
func (f *commandFlags) parse(args []string) (string, error) {
	if err := f.Parse(args); err != nil {
		return "", err
	}
	if f.project == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		return cwd, nil
	}
	return filepath.Abs(f.project)
}

// parseProject is parse, then the project that directory belongs to: the
// nearest directory above it with a .ilmek.toml or a .git (see package
// project). The shim finds its project the same way, so a command run in a
// subdirectory and an editor opened there agree on the project, and so on the
// container's name.
func (f *commandFlags) parseProject(args []string) (project.Result, error) {
	dir, err := f.parse(args)
	if err != nil {
		return project.Result{}, err
	}
	// Before anything starts: a mistyped --project must not reach the engine,
	// where a bind mount of a path that is not there is an error at best and a
	// new directory owned by root at worst. `down` is the exception, so that a
	// container whose project was deleted can still be stopped.
	if f.Name() != "down" {
		switch fi, err := os.Stat(dir); {
		case err != nil:
			return project.Result{}, fmt.Errorf("%s: --project %s: %s", f.Name(), dir, describePathError(err))
		case !fi.IsDir():
			return project.Result{}, fmt.Errorf("%s: --project %s is not a directory", f.Name(), dir)
		}
	}
	return project.Find([]string{dir})
}

// describePathError says why a path cannot be used, without the path again.
func describePathError(err error) string {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "no such directory"
	case errors.Is(err, fs.ErrPermission):
		return "permission denied"
	}
	return err.Error()
}

// parseProjectOnly is for commands that take nothing but --project:
// anything left over is a mistake (a mistyped command word would otherwise
// be silently ignored), so it is rejected.
func parseProjectOnly(cmd string, args []string) (project.Result, error) {
	f := newFlags(cmd)
	found, err := f.parseProject(args)
	if err != nil {
		return project.Result{}, err
	}
	if f.NArg() > 0 {
		return project.Result{}, fmt.Errorf("%s: unexpected argument %q (see `ilmek help`)", cmd, f.Arg(0))
	}
	return found, nil
}

func noArgs(cmd string, args []string) error {
	if len(args) > 0 {
		if args[0] == "-h" || args[0] == "--help" {
			return flag.ErrHelp
		}
		return fmt.Errorf("%s: unexpected argument %q (see `ilmek help`)", cmd, args[0])
	}
	return nil
}

func cmdSetup(args []string) error {
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	fs.SetOutput(io.Discard) // errors are reported once, by Run
	engineFlag := fs.String("engine", "", "")
	diffFlag := fs.Bool("diff", false, "")
	toolFlag := fs.String("tool", "", "")
	toFlag := fs.String("to", "", "")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return flag.ErrHelp
		}
		return fmt.Errorf("setup: %w (see `ilmek help`)", err)
	}
	isDiff := *diffFlag || *toolFlag != ""
	var toSet bool
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "to" {
			toSet = true
		}
	})
	isExport := toSet
	if isExport && strings.TrimSpace(*toFlag) == "" {
		return errors.New("setup: --to directory path is empty")
	}
	if isDiff && isExport {
		return errors.New("setup: --to cannot be combined with --diff or --tool")
	}

	scopes := fs.Args()
	if !isDiff && !isExport {
		if err := noArgs("setup", scopes); err != nil {
			return err
		}
	}

	var engine string
	var err error
	if (isDiff || isExport) && *engineFlag != "" {
		if *engineFlag != "podman" && *engineFlag != "docker" {
			return fmt.Errorf("setup: --engine must be podman or docker, not %q", *engineFlag)
		}
		engine = *engineFlag
	} else {
		engine, err = setupEngine(*engineFlag)
		if err != nil {
			if isExport && *engineFlag == "" {
				fmt.Fprintf(os.Stderr, "ilmek: warning: %v; exporting podman defaults (pass --engine docker for docker)\n", err)
				engine = "podman"
			} else {
				return err
			}
		}
	}

	var dir string
	if !isExport {
		dir, err = config.Dir()
		if err != nil {
			return err
		}
		if !isDiff {
			alreadySetup, err := isConfigDirInitialized(dir)
			if err != nil {
				return err
			}
			if alreadySetup {
				fmt.Printf("%s is already set up (nothing changed)\n", dir)
				fmt.Println("  review changes vs defaults: ilmek setup --diff [core|templates]")
				fmt.Println("  merge interactively:        ilmek setup --tool \"nvim -d\" [core|templates]")
				fmt.Println("  export fresh defaults:      ilmek setup --to <dir> [core|templates]")
				fmt.Println("  update shims:               ilmek sync")
				return nil
			}
		}
	}

	refFiles, err := setupReferenceFiles(engine)
	if err != nil {
		return err
	}

	if isExport {
		return exportSetupFiles(*toFlag, refFiles, scopes)
	}

	if isDiff {
		if err := requireSetup(); err != nil {
			return err
		}
		scoped, err := filterSetupFiles(refFiles, scopes)
		if err != nil {
			return err
		}
		return diffReferenceFiles(dir, scoped, *toolFlag, "only in binary defaults", "ilmek setup --to <dir>")
	}

	if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // G301: the config directory holds routes and shims, nothing secret; 755 as for any config directory
		return err
	}
	if err := writeSetupFiles(dir, refFiles); err != nil {
		return err
	}

	names, err := config.AllKnownBinaryNames("")
	if err != nil {
		return err
	}
	shimsDir, _, err := syncShims(names)
	if err != nil {
		return err
	}
	fmt.Printf("%s ready (%d shim(s) in %s)\n", dir, len(names), shimsDir)
	fmt.Printf("  universal image recipe: %s (auto-built on `ilmek up`)\n", filepath.Join(dir, "universal", "Containerfile"))
	fmt.Printf("  project templates:      %s (used by `ilmek init`; customize freely)\n", filepath.Join(dir, "templates"))
	fmt.Println("  note: templates/default/project/ ships both Makefile and justfile, both mounted :ro in compose.yaml;")
	fmt.Println("        if you remove one, remove its mount line in compose.yaml too.")
	if *engineFlag == "" {
		if _, lookErr := exec.LookPath(engine); lookErr != nil {
			if engine == "podman" {
				if _, dockerErr := exec.LookPath("docker"); dockerErr == nil {
					fmt.Printf("  note: podman is not on PATH, but docker is; remove %s and run `ilmek setup --engine docker` to use docker instead\n", dir)
				} else {
					fmt.Printf("  note: neither podman nor docker was found on PATH yet; install %s (or remove %s and run `ilmek setup --engine docker`)\n", engine, dir)
				}
			} else {
				fmt.Printf("  note: %s was not found on PATH yet\n", engine)
			}
		}
	}
	return nil
}

// isConfigDirInitialized reports whether configDir already exists and is non-empty.
// An absent or completely empty directory is treated as uninitialized so `ilmek setup`
// can bootstrap it; once initialized, plain `ilmek setup` is a no-op and never
// resurrects files the user intentionally deleted.
func isConfigDirInitialized(configDir string) (bool, error) {
	entries, err := os.ReadDir(configDir)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return len(entries) > 0, nil
}

func normalizeSetupScope(raw string) (string, error) {
	s := path.Clean(strings.Trim(filepath.ToSlash(raw), "/"))
	if s == "" || s == "." || s == ".." || strings.HasPrefix(s, "../") {
		return "", fmt.Errorf("setup: invalid scope %q", raw)
	}
	return s, nil
}

// filterSetupFiles narrows refFiles by optional scope arguments:
//   - empty scopes: all reference files
//   - "core": runtime config files outside templates/
//   - "templates": all built-in templates under templates/
//   - any other string: exact relative file path or directory prefix
func filterSetupFiles(refFiles map[string]string, scopes []string) (map[string]string, error) {
	if len(scopes) == 0 {
		return refFiles, nil
	}
	out := make(map[string]string)
	for _, raw := range scopes {
		s, err := normalizeSetupScope(raw)
		if err != nil {
			return nil, err
		}
		matched := 0
		switch s {
		case "core":
			for rel, content := range refFiles {
				if !strings.HasPrefix(rel, "templates/") {
					out[rel] = content
					matched++
				}
			}
		case "templates":
			for rel, content := range refFiles {
				if strings.HasPrefix(rel, "templates/") {
					out[rel] = content
					matched++
				}
			}
		default:
			prefix := s + "/"
			for rel, content := range refFiles {
				if rel == s || strings.HasPrefix(rel, prefix) {
					out[rel] = content
					matched++
				}
			}
		}
		if matched == 0 {
			return nil, fmt.Errorf("setup: unknown scope %q (use \"core\", \"templates\", or a relative path such as \"universal-compose.yaml\" or \"templates/default\")", raw)
		}
	}
	return out, nil
}

// exportSetupFiles writes the selected reference files into targetDir without
// touching ~/.config/ilmek or shims. targetDir must not exist yet or must be empty.
// When a single directory scope is given (e.g. "templates" or "templates/default"),
// that prefix is stripped so targetDir becomes the exported directory itself.
func exportSetupFiles(targetDir string, refFiles map[string]string, scopes []string) error {
	scoped, err := filterSetupFiles(refFiles, scopes)
	if err != nil {
		return err
	}
	absTarget, err := filepath.Abs(targetDir)
	if err != nil {
		return err
	}
	if fi, err := os.Stat(absTarget); err == nil {
		if !fi.IsDir() {
			return fmt.Errorf("setup: --to %s: not a directory", absTarget)
		}
		entries, err := os.ReadDir(absTarget)
		if err != nil {
			return fmt.Errorf("setup: --to %s: %w", absTarget, err)
		}
		if len(entries) > 0 {
			return fmt.Errorf("setup: --to %s: directory is not empty (pass a new or empty directory)", absTarget)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("setup: --to %s: %w", absTarget, err)
	}

	stripPrefix := ""
	if len(scopes) == 1 {
		s, err := normalizeSetupScope(scopes[0])
		if err == nil && s != "core" {
			prefix := s + "/"
			allUnderPrefix := len(scoped) > 0
			for rel := range scoped {
				if !strings.HasPrefix(rel, prefix) {
					allUnderPrefix = false
					break
				}
			}
			if allUnderPrefix {
				stripPrefix = prefix
			}
		}
	}

	if err := os.MkdirAll(absTarget, 0o755); err != nil { //nolint:gosec // G301: exported template/config dir holds non-secret files
		return err
	}
	rels := make([]string, 0, len(scoped))
	for rel := range scoped {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	for _, rel := range rels {
		outRel := strings.TrimPrefix(rel, stripPrefix)
		dest := filepath.Join(absTarget, filepath.FromSlash(outRel))
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil { //nolint:gosec // G301: exported template/config subdirs hold non-secret files
			return err
		}
		if err := os.WriteFile(dest, []byte(scoped[rel]), 0o644); err != nil { //nolint:gosec // G306: exported default config/template file
			return err
		}
	}
	fmt.Printf("exported %d file(s) to %s\n", len(rels), absTarget)
	return nil
}

// setupEngine is the engine setup writes its files for: --engine if given,
// otherwise the one an existing config.toml already names, otherwise podman.
// setup never overwrites a file, so --engine against a config.toml that names
// the other engine is an error and not a quiet half-change.
func setupEngine(flagValue string) (string, error) {
	if flagValue != "" && flagValue != "podman" && flagValue != "docker" {
		return "", fmt.Errorf("setup: --engine must be podman or docker, not %q", flagValue)
	}
	rootPath, err := config.RootConfigPath()
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(rootPath); err != nil {
		if flagValue != "" {
			return flagValue, nil
		}
		return "podman", nil
	}
	root, err := config.LoadRoot()
	if err != nil {
		return "", err
	}
	if flagValue != "" && flagValue != root.OCIEngine {
		return "", fmt.Errorf("setup: %s already says oci_engine = %q and setup never overwrites a file; edit it (and universal-compose.yaml) yourself, or remove the files and run setup again", rootPath, root.OCIEngine)
	}
	return root.OCIEngine, nil
}

// syncShims makes sure the shims directory (created if needed) holds a
// shim for every one of names, says so for each it had to create or fix,
// and returns the directory and how many that was.
func syncShims(names []string) (shimsDir string, added int, err error) {
	shimsDir, err = config.ShimsDir()
	if err != nil {
		return "", 0, err
	}
	if err := os.MkdirAll(shimsDir, 0o755); err != nil { //nolint:gosec // G301: the shims directory holds links to this program, nothing secret
		return "", 0, err
	}
	self, err := os.Executable()
	if err != nil {
		return "", 0, err
	}
	prepareShimsSync(shimsDir, names)
	// A file of yours where a shim should go is left alone, and does not stop
	// the others: a sync that quit at the first one would leave every later
	// program without a shim, and say nothing about them.
	var blocked []string
	for _, name := range names {
		changed, note, err := ensureShim(shimsDir, self, name)
		switch {
		case errors.Is(err, fs.ErrExist):
			fmt.Fprintf(os.Stderr, "ilmek: %s is not a link to ilmek, so it is left alone: move or delete it, then run `ilmek sync`\n",
				filepath.Join(shimsDir, shimFileName(name)))
			blocked = append(blocked, name)
		case err != nil:
			return "", 0, fmt.Errorf("shimming %q: %w", name, err)
		case changed:
			if note != "" {
				fmt.Fprintf(os.Stderr, "ilmek: warning: %s: %s\n", filepath.Join(shimsDir, shimFileName(name)), note)
			}
			fmt.Printf("shimmed %s\n", filepath.Join(shimsDir, shimFileName(name)))
			added++
		}
	}
	if len(blocked) > 0 {
		return shimsDir, added, fmt.Errorf("no shim for %s (see above)", strings.Join(blocked, ", "))
	}
	return shimsDir, added, nil
}

// writeIfMissing creates path with content unless it already exists (an
// existing file is yours, and is never touched).
func writeIfMissing(path, content string) error {
	_, err := os.Stat(path)
	if err == nil {
		return nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil { //nolint:gosec // G306: config files with routes and compose settings, nothing secret
		return err
	}
	fmt.Println("wrote", path)
	return nil
}

// requireSetup says what to do when ilmek has not been set up on this machine
// yet. Without it `sync` reports "up to date, 0 programs" and `up` hands the
// compose tool a file that is not there.
func requireSetup() error {
	dir, err := config.Dir()
	if err != nil {
		return err
	}
	initialized, err := isConfigDirInitialized(dir)
	if err != nil {
		return err
	}
	if !initialized {
		return fmt.Errorf("%s is not set up yet: run `ilmek setup` first", dir)
	}
	return nil
}

func cmdSync(args []string) error {
	found, err := parseProjectOnly("sync", args)
	if err != nil {
		return err
	}
	if err := requireSetup(); err != nil {
		return err
	}
	names, err := config.AllKnownBinaryNames(found.Root)
	if err != nil {
		return err
	}
	_, added, err := syncShims(names)
	if err != nil {
		return err
	}

	if added == 0 {
		fmt.Printf("already up to date (%d known LSP(s), all shimmed)\n", len(names))
	} else {
		fmt.Printf("added %d shim(s), %d already up to date\n", added, len(names)-added)
	}
	return nil
}

func loadEngine() (container.Engine, error) {
	root, err := config.LoadRoot()
	if err != nil {
		return container.Engine{}, err
	}
	return container.New(root.OCIEngine), nil
}

func cmdUp(args []string) error   { return cmdCompose("up", args) }
func cmdDown(args []string) error { return cmdCompose("down", args) }

// cmdCompose starts ("up") or stops ("down") the universal container of a
// project.
func cmdCompose(verb string, args []string) error {
	found, err := parseProjectOnly(verb, args)
	if err != nil {
		return err
	}
	if err := requireSetup(); err != nil {
		return err
	}
	root := found.Root
	if verb == "up" && !found.Found && project.IsHomeOrRoot(root) {
		// Nothing marks this as a project, and the folder itself would be
		// mounted into the container: for your home directory that is
		// everything you have, your keys included.
		return fmt.Errorf("up: refusing to use %s as a project: it is your home directory (or /), and it has no %s or .git of its own, "+
			"so everything in it would be mounted into a container. Go into a project directory first; "+
			"if you really do want this directory, create a %s in it yourself", root, config.ProjectConfigFile, config.ProjectConfigFile)
	}
	name, err := naming.UniversalContainer(root)
	if err != nil {
		return err
	}
	files, gitNote, err := universalComposeFiles(root)
	if err != nil {
		return err
	}
	engine, err := loadEngine()
	if err != nil {
		return err
	}
	if engine.UsingBroker() {
		return fmt.Errorf("%s: cannot run in broker mode (%s); start or stop containers on the host", verb, engine.BrokerSocket)
	}
	if verb == "up" {
		if err := ensureUniversalImage(engine, files[0]); err != nil {
			return err
		}
		fmt.Printf("starting universal container %q for %s\n", name, root)
		fmt.Printf("project: %s (%s)\n", root, found.Why)
		fmt.Println(gitNote)
		if err := engine.ComposeUp(files, name, root); err != nil {
			return err
		}
		if !found.Found { // nothing marks this directory as a project yet
			return plantProjectFile(root)
		}
		return nil
	}
	fmt.Printf("stopping universal container %q for %s\n", name, root)
	if err := engine.ComposeDown(files, name, root); err != nil {
		return err
	}
	return removePlantedProjectFile(root)
}

// plantProjectFile writes the project file `up` plants in a directory that has
// neither a .ilmek.toml nor a .git above it, so that the editor's shim
// finds the same project. It is written after the container started, so a
// failed up leaves nothing behind, and never over an existing file.
func plantProjectFile(project string) error {
	path := filepath.Join(project, config.ProjectConfigFile)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644) //nolint:gosec // G304: the project file in the project's own directory; made exclusively, never over an existing file
	if err != nil {
		return err
	}
	if _, err := f.WriteString(plantedProjectFile); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	fmt.Printf("created %s: it marks this directory as the project (`ilmek down` removes it)\n", path)
	return nil
}

// removePlantedProjectFile is the other half, run by down: it deletes the
// project file only if it is exactly what up wrote, so it can never remove
// something you edited. A file that is not ours is not mentioned at all; one
// that is ours but was changed is left, and down says so.
func removePlantedProjectFile(project string) error {
	path := filepath.Join(project, config.ProjectConfigFile)
	data, err := os.ReadFile(path) //nolint:gosec // G304: the project file in the project's own directory, only compared with what up wrote
	if err != nil {
		return nil //nolint:nilerr // none, or not readable: nothing of ours to remove
	}
	text := strings.TrimPrefix(string(data), "\xef\xbb\xbf")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	switch {
	case text == plantedProjectFile:
		if err := os.Remove(path); err != nil {
			return err
		}
		fmt.Printf("removed %s (`ilmek up` had created it)\n", path)
	case strings.HasPrefix(text, plantedProjectFileMarker):
		fmt.Printf("left %s in place: it was changed after `ilmek up` created it\n", path)
	}
	return nil
}

// universalComposeFiles are the compose files for this project's universal
// container: universal-compose.yaml, plus universal-compose.git.yaml when the
// project has a .git (it mounts it read-only; see that file). Up and down both
// ask here, so they cannot disagree. The note says in one line what was
// decided. A project without a .git must still start, so that is no error.
func universalComposeFiles(project string) (files []string, gitNote string, err error) {
	composePath, err := config.UniversalComposePath()
	if err != nil {
		return nil, "", err
	}
	gitComposePath, err := config.UniversalGitComposePath()
	if err != nil {
		return nil, "", err
	}
	if _, err := os.Stat(composePath); errors.Is(err, fs.ErrNotExist) {
		return nil, "", fmt.Errorf("%s does not exist (export a fresh copy with `ilmek setup --to <dir> core`)", composePath)
	}
	files = []string{composePath}
	if _, err := os.Stat(filepath.Join(project, ".git")); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return files, ".git: this project has none, nothing to make read-only", nil
		}
		return files, fmt.Sprintf(".git: cannot be read (%v), so it is not made read-only", err), nil
	}
	if _, err := os.Stat(gitComposePath); err != nil {
		return files, fmt.Sprintf(".git: stays writable in the container, because %s is missing (export a fresh copy with `ilmek setup --to <dir> core`)", gitComposePath), nil //nolint:nilerr // said in the note: not an error, the container must still start
	}
	return append(files, gitComposePath), ".git: read-only in the container", nil
}

// cmdStatus reports the universal container for the project and the
// routes that apply to it. By default only the project's own routes are
// listed (the universal table can be long and is one `cat` away); --all
// lists every route the shim would resolve - the universal
// definitions.toml table with the project's .ilmek.toml layered on
// top. A name the project does not define is not an error either way: it
// falls back to the universal table, which is what makes the universal
// environment usable with no per-project setup.
func cmdStatus(args []string) error {
	f := newFlags("status")
	all := false
	asJSON := false
	f.BoolVar(&all, "all", false, "")
	f.BoolVar(&all, "a", false, "")
	f.BoolVar(&asJSON, "json", false, "")
	found, err := f.parseProject(args)
	if err != nil {
		return err
	}
	project := found.Root
	if f.NArg() > 0 {
		return fmt.Errorf("status: unexpected argument %q (see `ilmek help`)", f.Arg(0))
	}
	if err := requireSetup(); err != nil {
		return err
	}
	universal, err := naming.UniversalContainer(project)
	if err != nil {
		return err
	}
	routes, err := config.ResolveSourced(project)
	if err != nil {
		return err
	}
	// A mistake in the formatters is shown by status, not allowed to hide the
	// rest of it: status is where you look to find out what is wrong.
	formats, formatsErr := config.LoadFormatRules(project)
	engine, err := loadEngine()
	if err != nil {
		return err
	}
	shimsDir, err := config.ShimsDir()
	if err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}

	// Probe all unique containers concurrently (one engine call per distinct
	// container, with a bounded timeout and short-circuit on missing engine).
	uniqueNames := map[string]struct{}{universal: {}}
	for _, r := range routes {
		if !all && r.Source == config.SourceUniversal {
			continue
		}
		if _, resolved, err := resolveStatusContainer(r.Route, project, universal); err == nil {
			uniqueNames[resolved] = struct{}{}
		}
	}
	if formatsErr == nil {
		for _, r := range formats {
			if !all && r.Source == config.SourceUniversal {
				continue
			}
			if r.Container == config.UniversalKeyword {
				uniqueNames[universal] = struct{}{}
			} else if c, err := r.ResolveContainer(project); err == nil {
				uniqueNames[c] = struct{}{}
			}
		}
	}

	probeCtx, cancelProbes := context.WithTimeout(context.Background(), doctorProbeTimeout)
	defer cancelProbes()

	var (
		cacheMu           sync.Mutex
		engineMissing     bool
		brokerUnavailable bool
		cache             = make(map[string]containerStatus, len(uniqueNames))
		wg                sync.WaitGroup
	)
	for name := range uniqueNames {
		wg.Add(1)
		go func(cName string) {
			defer wg.Done()
			s := containerStatus{State: "stopped"}
			pid, err := engine.PIDContext(probeCtx, cName)
			switch {
			case err == nil:
				s = containerStatus{State: "running", PID: pid}
			case errors.Is(err, container.ErrEngineMissing):
				s = containerStatus{State: "unknown", Detail: "container engine not found"}
				cacheMu.Lock()
				engineMissing = true
				cacheMu.Unlock()
			case errors.Is(err, container.ErrBrokerUnavailable):
				s = containerStatus{State: "unknown", Detail: "broker not reachable"}
				cacheMu.Lock()
				brokerUnavailable = true
				cacheMu.Unlock()
			case errors.Is(err, context.DeadlineExceeded):
				s = containerStatus{State: "unknown", Detail: "timed out"}
			}
			cacheMu.Lock()
			cache[cName] = s
			cacheMu.Unlock()
		}(name)
	}
	wg.Wait()

	statusFn := func(name string) containerStatus {
		if s, ok := cache[name]; ok {
			return s
		}
		if engineMissing {
			s := containerStatus{State: "unknown", Detail: "container engine not found"}
			cache[name] = s
			return s
		}
		if brokerUnavailable {
			s := containerStatus{State: "unknown", Detail: "broker not reachable"}
			cache[name] = s
			return s
		}
		s := containerStatus{State: "stopped"}
		pid, err := engine.PIDContext(probeCtx, name)
		switch {
		case err == nil:
			s = containerStatus{State: "running", PID: pid}
		case errors.Is(err, container.ErrEngineMissing):
			engineMissing = true
			s = containerStatus{State: "unknown", Detail: "container engine not found"} // not "stopped": nobody could be asked
		case errors.Is(err, container.ErrBrokerUnavailable):
			brokerUnavailable = true
			s = containerStatus{State: "unknown", Detail: "broker not reachable"}
		case errors.Is(err, context.DeadlineExceeded):
			s = containerStatus{State: "unknown", Detail: "timed out"}
		}
		cache[name] = s
		return s
	}
	in := statusInput{
		Project:   project,
		Universal: universal,
		All:       all,
		Routes:    routes,
		Formats:   formats,
		FormatErr: formatsErr,
		ShimsDir:  shimsDir,
		Self:      self,
		State:     func(name string) string { return statusFn(name).String() },
		Status:    statusFn,
		Readlink:  os.Readlink,
	}
	if asJSON {
		return printStatusJSON(os.Stdout, in)
	}
	return printStatus(os.Stdout, in)
}

type containerStatus struct {
	State  string // "running", "stopped", or "unknown"
	PID    int    // set when State == "running"
	Detail string // human-facing detail when State == "unknown"
}

func (s containerStatus) String() string {
	switch s.State {
	case "running":
		if s.PID > 0 {
			return fmt.Sprintf("running (pid %d)", s.PID)
		}
		return "running"
	case "unknown":
		if s.Detail != "" {
			return "unknown: " + s.Detail
		}
		return "unknown"
	default:
		return "stopped"
	}
}

func (s containerStatus) Running() bool {
	return s.State == "running"
}

// statusInput is everything printStatus needs, with the two things that
// touch the outside world (the container engine and the shims dir)
// injected so the layout can be tested without either.
type statusInput struct {
	Project   string
	Universal string // computed universal container name for Project
	All       bool   // also list the universal table's routes
	Routes    []config.SourcedRoute
	Formats   []config.FormatRule // the formatters found, sorted by pattern
	FormatErr error               // why they could not be read, if they could not
	ShimsDir  string
	Self      string                                 // path this binary's shims should point at
	State     func(container string) string          // "running (pid N)" / "stopped"
	Status    func(container string) containerStatus // optional structured status (used by cmdStatus & JSON)
	Readlink  func(path string) (string, error)      // os.Readlink
	ShimState func(name string) string               // optional override for tests (OS-independent)
}

type statusJSON struct {
	Project                    string                `json:"project"`
	ShimsDir                   string                `json:"shims_dir"`
	Universal                  statusUniversalJSON   `json:"universal"`
	Routes                     []statusRouteJSON     `json:"routes"`
	Formatters                 []statusFormatterJSON `json:"formatters"`
	HiddenUniversalRoutes      int                   `json:"hidden_universal_routes,omitempty"`
	HiddenUniversalBrokenShims int                   `json:"hidden_universal_broken_shims,omitempty"`
	HiddenUniversalFormatters  int                   `json:"hidden_universal_formatters,omitempty"`
	FormatError                string                `json:"format_error,omitempty"`
}

type statusUniversalJSON struct {
	Container   string `json:"container"`
	State       string `json:"state"`
	StateDetail string `json:"state_detail,omitempty"`
	PID         int    `json:"pid,omitempty"`
	Running     bool   `json:"running"`
}

type statusRouteJSON struct {
	Name              string `json:"name"`
	Source            string `json:"source"`
	Container         string `json:"container"`
	ResolvedContainer string `json:"resolved_container"`
	Mount             string `json:"mount"`
	State             string `json:"state"`
	StateDetail       string `json:"state_detail,omitempty"`
	PID               int    `json:"pid,omitempty"`
	Running           bool   `json:"running"`
	Shim              string `json:"shim"`
	ShimPath          string `json:"shim_path"`
}

type statusFormatterJSON struct {
	Pattern           string     `json:"pattern"`
	Source            string     `json:"source"`
	Container         string     `json:"container"`
	ResolvedContainer string     `json:"resolved_container"`
	State             string     `json:"state"`
	StateDetail       string     `json:"state_detail,omitempty"`
	PID               int        `json:"pid,omitempty"`
	Running           bool       `json:"running"`
	Steps             [][]string `json:"steps"`
}

func containerStatusOf(in statusInput, name string) containerStatus {
	if in.Status != nil {
		return in.Status(name)
	}
	raw := in.State(name)
	switch {
	case raw == "running" || strings.HasPrefix(raw, "running "):
		return containerStatus{State: "running"}
	case raw == "unknown":
		return containerStatus{State: "unknown"}
	case strings.HasPrefix(raw, "unknown: "):
		return containerStatus{State: "unknown", Detail: strings.TrimPrefix(raw, "unknown: ")}
	default:
		return containerStatus{State: "stopped"}
	}
}

func resolveStatusContainer(r config.Route, project, universal string) (display, resolved string, err error) {
	if r.Container == config.UniversalKeyword {
		return config.UniversalKeyword, universal, nil
	}
	c, err := r.ResolveContainer(project)
	if err != nil {
		return "", "", err
	}
	return c, c, nil
}

// shimStatusCode normalizes a human-facing shimState string to a stable
// machine-readable code ("ok", "missing", "stale") for JSON output.
func shimStatusCode(state string) string {
	switch {
	case state == "ok":
		return "ok"
	case strings.HasPrefix(state, "missing"):
		return "missing"
	case strings.HasPrefix(state, "stale"):
		return "stale"
	default:
		return state
	}
}

func printStatusJSON(w io.Writer, in statusInput) error {
	univSt := containerStatusOf(in, in.Universal)
	out := statusJSON{
		Project:  in.Project,
		ShimsDir: in.ShimsDir,
		Universal: statusUniversalJSON{
			Container:   in.Universal,
			State:       univSt.State,
			StateDetail: univSt.Detail,
			PID:         univSt.PID,
			Running:     univSt.Running(),
		},
		Routes:     make([]statusRouteJSON, 0),
		Formatters: make([]statusFormatterJSON, 0),
	}

	for _, r := range in.Routes {
		if !in.All && r.Source != config.SourceProject {
			out.HiddenUniversalRoutes++
			if shimStatusCode(shimState(in, r.Name)) != "ok" {
				out.HiddenUniversalBrokenShims++
			}
			continue
		}
		displayContainer, resolvedContainer, err := resolveStatusContainer(r.Route, in.Project, in.Universal)
		if err != nil {
			return err
		}
		st := containerStatusOf(in, resolvedContainer)
		out.Routes = append(out.Routes, statusRouteJSON{
			Name:              r.Name,
			Source:            r.Source,
			Container:         displayContainer,
			ResolvedContainer: resolvedContainer,
			Mount:             r.ResolveMount(in.Project),
			State:             st.State,
			StateDetail:       st.Detail,
			PID:               st.PID,
			Running:           st.Running(),
			Shim:              shimStatusCode(shimState(in, r.Name)),
			ShimPath:          filepath.Join(in.ShimsDir, shimFileName(r.Name)),
		})
	}

	if in.FormatErr != nil {
		out.FormatError = in.FormatErr.Error()
	} else {
		for _, r := range in.Formats {
			if !in.All && r.Source != config.SourceProject {
				out.HiddenUniversalFormatters++
				continue
			}
			displayContainer, resolvedContainer, err := resolveStatusContainer(r.Route, in.Project, in.Universal)
			if err != nil {
				return err
			}
			st := containerStatusOf(in, resolvedContainer)
			out.Formatters = append(out.Formatters, statusFormatterJSON{
				Pattern:           r.Pattern,
				Source:            r.Source,
				Container:         displayContainer,
				ResolvedContainer: resolvedContainer,
				State:             st.State,
				StateDetail:       st.Detail,
				PID:               st.PID,
				Running:           st.Running(),
				Steps:             r.Steps,
			})
		}
	}

	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}

func printStatus(w io.Writer, in statusInput) error {
	// Without --all the universal rows are hidden, but not their problems:
	// a universal LSP added to definitions.toml with no `sync` yet would
	// otherwise fail with nothing here hinting at why.
	type statusRow struct {
		route    config.SourcedRoute
		display  string
		resolved string
	}
	var shown []statusRow
	hidden, hiddenBroken := 0, 0
	for _, r := range in.Routes {
		if in.All || r.Source == config.SourceProject {
			display, resolved, err := resolveStatusContainer(r.Route, in.Project, in.Universal)
			if err != nil {
				return err
			}
			shown = append(shown, statusRow{route: r, display: display, resolved: resolved})
			continue
		}
		hidden++
		if shimState(in, r.Name) != "ok" {
			hiddenBroken++
		}
	}

	fmt.Fprintf(w, "project:   %s\nuniversal: %s (%s)\n", in.Project, in.Universal, in.State(in.Universal))

	fmt.Fprintln(w)
	if len(shown) == 0 {
		if in.All {
			fmt.Fprintln(w, "no routes")
		} else {
			fmt.Fprintln(w, "no project-specific routes")
		}
	} else {
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		if in.All {
			fmt.Fprintln(tw, "NAME\tFROM\tCONTAINER\tMOUNT\tSTATE\tSHIM")
		} else {
			fmt.Fprintln(tw, "NAME\tCONTAINER\tMOUNT\tSTATE\tSHIM")
		}
		for _, row := range shown {
			from := ""
			if in.All {
				from = row.route.Source + "\t"
			}
			fmt.Fprintf(tw, "%s\t%s%s\t%s\t%s\t%s\n",
				row.route.Name, from, row.display, row.route.ResolveMount(in.Project),
				in.State(row.resolved), shimState(in, row.route.Name))
		}
		if err := tw.Flush(); err != nil {
			return err
		}
	}

	if hidden > 0 {
		fmt.Fprintf(w, "\n+ %d universal route(s) (--all to list)", hidden)
		if hiddenBroken > 0 {
			fmt.Fprintf(w, "; %d shim(s) missing or stale - run `ilmek sync`", hiddenBroken)
		}
		fmt.Fprintln(w)
	}
	return printFormatters(w, in)
}

// printFormatters lists what formats which files: the project's own
// formatters, and with --all the universal ones too. A formatter config that
// cannot be read is always shown, in full: this is where to look for why a
// format does nothing.
func printFormatters(w io.Writer, in statusInput) error {
	fmt.Fprintln(w)
	if in.FormatErr != nil {
		fmt.Fprintf(w, "formatters: CONFIG ERROR, none are in use until it is fixed:\n  %v\n", in.FormatErr)
		return nil //nolint:nilerr // the error is shown to the user right above: status itself worked
	}
	type fmtRow struct {
		rule     config.FormatRule
		display  string
		resolved string
	}
	var shown []fmtRow
	hidden := 0
	for _, r := range in.Formats {
		if in.All || r.Source == config.SourceProject {
			display, resolved, err := resolveStatusContainer(r.Route, in.Project, in.Universal)
			if err != nil {
				return err
			}
			shown = append(shown, fmtRow{rule: r, display: display, resolved: resolved})
		} else {
			hidden++
		}
	}
	if len(shown) == 0 {
		if in.All {
			fmt.Fprintln(w, "no formatters")
		} else {
			fmt.Fprintln(w, "no project-specific formatters")
		}
	} else {
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		if in.All {
			fmt.Fprintln(tw, "FORMATS\tFROM\tCONTAINER\tSTATE\tCOMMAND")
		} else {
			fmt.Fprintln(tw, "FORMATS\tCONTAINER\tSTATE\tCOMMAND")
		}
		for _, row := range shown {
			from := ""
			if in.All {
				from = row.rule.Source + "\t"
			}
			fmt.Fprintf(tw, "%s\t%s%s\t%s\t%s\n", row.rule.Pattern, from, row.display, in.State(row.resolved), chainLine(row.rule.Steps))
		}
		if err := tw.Flush(); err != nil {
			return err
		}
	}
	if hidden > 0 {
		fmt.Fprintf(w, "\n+ %d universal formatter(s) (--all to list)\n", hidden)
	}
	return nil
}

// chainLine writes the commands of a formatter for people to read: one
// command as it is, a chain with " | " between the commands, as in a shell
// (the chain is not run by a shell: each command finishes before the next).
func chainLine(steps [][]string) string {
	parts := make([]string, len(steps))
	for i, argv := range steps {
		parts[i] = commandLine(argv)
	}
	return strings.Join(parts, " | ")
}

// commandLine writes a command for people to read: arguments with spaces or
// quotes are quoted, the others are not.
func commandLine(argv []string) string {
	parts := make([]string, len(argv))
	for i, a := range argv {
		parts[i] = a
		if a == "" || strings.ContainsAny(a, " \t\"'") {
			parts[i] = strconv.Quote(a)
		}
	}
	return strings.Join(parts, " ")
}

// shimState says whether the shim for name exists and matches this very binary
// (a symlink on Unix, or a hardlink on Windows).
func shimState(in statusInput, name string) string {
	if in.ShimState != nil {
		return in.ShimState(name)
	}
	return defaultShimState(in, name)
}

// cmdRun execs the given editor command with PATH prefixed by the shims
// dir. The "--" before the command is optional. The project is not named
// here: each language server learns it from the editor's own initialize
// request.
// It intentionally replaces the current process (execve) rather than
// fork/exec-and-wait: no ilmek process is left running as a parent,
// so there is nothing to leave behind or leak as a zombie once the editor
// itself exits.
func cmdRun(args []string) error {
	if len(args) > 0 && (args[0] == "-h" || args[0] == "--help") {
		return flag.ErrHelp
	}
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	if len(args) > 0 && strings.HasPrefix(args[0], "--project") {
		return errors.New("run no longer takes --project: each language server learns the project from the editor's own initialize request")
	}
	if len(args) == 0 {
		return errors.New("usage: ilmek run [--] <editor> [args...]")
	}

	if err := requireSetup(); err != nil {
		return err
	}
	shimsDir, err := config.ShimsDir()
	if err != nil {
		return err
	}

	editorPath, err := exec.LookPath(args[0])
	if errors.Is(err, exec.ErrNotFound) {
		return fmt.Errorf("run: %q is not in your PATH", args[0])
	}
	if err != nil {
		return fmt.Errorf("run: %q: %w", args[0], err)
	}

	warnIfNoEmbeddedAgents()
	return execEditor(editorPath, args, editorEnv(os.Environ(), shimsDir))
}

func isPathEnvKey(k string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(k, "PATH")
	}
	return k == "PATH"
}

func hasPathPrefix(rest, shimsDir, front string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(rest, shimsDir) || (len(rest) >= len(front) && strings.EqualFold(rest[:len(front)], front))
	}
	return rest == shimsDir || strings.HasPrefix(rest, front)
}

// editorEnv returns env as the editor should see it: the shims dir at the
// front of PATH, once, however deeply `run` is nested.
func editorEnv(env []string, shimsDir string) []string {
	front := shimsDir + string(os.PathListSeparator)
	pathSet := false
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		if k, rest, ok := strings.Cut(kv, "="); ok && isPathEnvKey(k) {
			if !pathSet {
				pathSet = true
				if hasPathPrefix(rest, shimsDir, front) {
					out = append(out, kv) // already there
				} else if rest == "" {
					out = append(out, k+"="+shimsDir)
				} else {
					out = append(out, k+"="+front+rest)
				}
			}
			continue
		}
		out = append(out, kv)
	}
	if !pathSet {
		out = append(out, "PATH="+shimsDir)
	}
	return out
}

// cmdClean removes every cached out-of-project file materialized by the
// shim's matcache package (see internal/matcache) - the whole
// /tmp/ilmek-cache tree, for every container, not scoped to any one
// project. There's no automatic eviction by design (cached files are tiny
// and a stale one costs nothing beyond re-running this), so this is the
// explicit "clean up after I'm done for now" sweep.
func cmdClean(args []string) error {
	if err := noArgs("clean", args); err != nil {
		return err
	}
	path, err := matcache.CleanAll()
	if err != nil {
		return fmt.Errorf("removing %s: %w", path, err)
	}
	fmt.Printf("removed %s\n", path)
	return nil
}

// cmdVersion prints which build this binary is. Shims are symlinks to one
// binary, so "which ilmek am I actually running" is a real question.
func cmdVersion(args []string) error {
	if err := noArgs("version", args); err != nil {
		return err
	}
	fmt.Println(versionString())
	return nil
}

// stampedVersion is set at build time (`make build` passes -X with the output of
// `git describe`): a tag such as v0.1.0 for a release, or the tag plus the
// commits since it. Empty in any other kind of build.
var stampedVersion string

// versionString says which build this is: the stamped version when there is
// one, else what the Go toolchain recorded in the binary: the
// VCS revision (plus a +dirty mark for uncommitted changes) for a `go
// build` inside the repo, else the module version (`go install ...@vX`).
func versionString() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "ilmek (no build info)"
	}
	rev, dirty := "", false
	for _, kv := range info.Settings {
		switch kv.Key {
		case "vcs.revision":
			rev = kv.Value
		case "vcs.modified":
			dirty = kv.Value == "true"
		}
	}
	version := info.Main.Version
	if stampedVersion != "" {
		version = stampedVersion
	} else if rev != "" {
		if len(rev) > 7 {
			rev = rev[:7]
		}
		version = rev
		if dirty {
			version += "+dirty"
		}
	} else if version == "" || version == "(devel)" {
		version = "dev"
	}
	agentInfo := "NO embedded agents - unsupported build"
	if agent.HasEmbedded() {
		agentInfo = "agents: " + strings.Join(agent.EmbeddedArches(), ", ")
	}
	return fmt.Sprintf("ilmek %s (%s, %s)", version, info.GoVersion, agentInfo)
}

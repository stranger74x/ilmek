// Package cli implements lsp-adapter's own command surface (init, sync,
// up, down, status, run, clean, version) - everything that happens when
// the binary is invoked as "lsp-adapter" rather than under one of its
// symlinked LSP names. On purpose this package never automatically starts
// or stops project-specific containers: only the universal environment
// gets a managed lifecycle (up/down); a project's own compose.yaml is
// entirely its own business.
package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"syscall"
	"text/tabwriter"

	"lsp-adapter/internal/config"
	"lsp-adapter/internal/container"
	"lsp-adapter/internal/matcache"
	"lsp-adapter/internal/naming"
)

func Run(args []string) int {
	if len(args) == 0 {
		printUsage(os.Stderr)
		return 1
	}
	cmd, rest := args[0], args[1:]
	var err error
	switch cmd {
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
	case "run":
		err = cmdRun(rest) // on success this never returns (execve)
	case "clean":
		err = cmdClean(rest)
	case "version", "-v", "--version":
		err = cmdVersion(rest)
	case "help", "-h", "--help":
		printUsage(os.Stdout) // asked for, so on stdout: `lsp-adapter help | grep run` works
		return 0
	default:
		fmt.Fprintf(os.Stderr, "lsp-adapter: unknown command %q\n\n", cmd)
		printUsage(os.Stderr)
		return 1
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "lsp-adapter: %v\n", err)
		return 1
	}
	return 0
}

func printUsage(w io.Writer) {
	fmt.Fprint(w, `lsp-adapter - transparent podman-exec LSP bridge

Usage:
  lsp-adapter init                          create ~/.config/lsp-adapter, default config and shims
  lsp-adapter sync    [--project DIR]       create any shim missing for the declared LSPs
                                            (run after editing definitions.toml or .lsp-adapter.toml)
  lsp-adapter up      [--project DIR]       start the universal container for a project
  lsp-adapter down    [--project DIR]       stop the universal container for a project
  lsp-adapter status  [--project DIR] [--all]
                                            show the universal container and the project's own
                                            routes; --all adds the universal fallback routes
  lsp-adapter run     [--project DIR] [--] CMD [ARGS...]
                                            exec CMD (your editor) with PATH and
                                            LSP_ADAPTER_PROJECT_ROOT set up
  lsp-adapter clean                         remove the cache of out-of-project files
                                            (/tmp/lsp-adapter-cache) - the only state lsp-adapter keeps
  lsp-adapter version                       print the build this binary was made from
`)
}

// parseProjectFlag pulls an optional leading "--project DIR" (or
// "--project=DIR"; defaults to cwd) off args, returning the resolved
// absolute project root and whatever args remain. Parsing stops at the
// first argument that is not a --project flag: for `run` that argument is
// the command to launch (or the "--" before it, which is left in the
// returned args for the caller to interpret), so a "--project" appearing
// after it belongs to that command and is passed through untouched instead
// of being swallowed.
func parseProjectFlag(args []string) (string, []string, error) {
	project := ""
	i := 0
loop:
	for i < len(args) {
		switch {
		case args[i] == "--project":
			if i+1 >= len(args) {
				return "", nil, errors.New("--project requires a value")
			}
			project = args[i+1]
			i += 2
		case strings.HasPrefix(args[i], "--project="):
			project = strings.TrimPrefix(args[i], "--project=")
			i++
		default:
			break loop
		}
	}
	if project == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return "", nil, err
		}
		project = cwd
	}
	abs, err := filepath.Abs(project)
	if err != nil {
		return "", nil, err
	}
	return abs, args[i:], nil
}

// parseProjectOnly is parseProjectFlag for commands that take nothing but
// --project: anything left over is a mistake (a mistyped flag would
// otherwise silently fall back to cwd), so it is rejected.
func parseProjectOnly(cmd string, args []string) (string, error) {
	project, rest, err := parseProjectFlag(args)
	if err != nil {
		return "", err
	}
	if len(rest) > 0 {
		return "", fmt.Errorf("%s: unexpected argument %q (see `lsp-adapter help`)", cmd, rest[0])
	}
	return project, nil
}

// noArgs rejects any argument for commands that take none.
func noArgs(cmd string, args []string) error {
	if len(args) > 0 {
		return fmt.Errorf("%s: unexpected argument %q (see `lsp-adapter help`)", cmd, args[0])
	}
	return nil
}

func cmdInit(args []string) error {
	if err := noArgs("init", args); err != nil {
		return err
	}
	dir, err := config.Dir()
	if err != nil {
		return err
	}
	shimsDir, err := config.ShimsDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(shimsDir, 0o755); err != nil {
		return err
	}

	rootPath, err := config.RootConfigPath()
	if err != nil {
		return err
	}
	defsPath, err := config.DefinitionsPath()
	if err != nil {
		return err
	}
	composePath, err := config.UniversalComposePath()
	if err != nil {
		return err
	}
	for _, f := range []struct{ path, content string }{
		{rootPath, defaultRootConfig},
		{defsPath, defaultDefinitions},
		{composePath, defaultUniversalCompose},
	} {
		if err := writeIfMissing(f.path, f.content); err != nil {
			return err
		}
	}

	names, err := config.AllKnownBinaryNames("")
	if err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	for _, name := range names {
		if err := ensureShim(shimsDir, self, name); err != nil {
			return err
		}
	}
	fmt.Printf("%s ready (%d shim(s) in %s)\n", dir, len(names), shimsDir)
	return nil
}

// writeIfMissing creates path with content unless it already exists (an
// existing file is yours, and is never touched).
func writeIfMissing(path, content string) error {
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		return nil
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		return err
	}
	fmt.Println("wrote", path)
	return nil
}

// cmdSync fills in any shim missing for what this project's config
// actually declares - the universal table plus (if present) the current
// project's own .lsp-adapter.toml. Run it after writing a new route, before
// starting the editor. Existing shims that already point at this binary
// are left untouched and not reported; only what actually changed is
// printed.
func cmdSync(args []string) error {
	project, err := parseProjectOnly("sync", args)
	if err != nil {
		return err
	}
	names, err := config.AllKnownBinaryNames(project)
	if err != nil {
		return err
	}
	shimsDir, err := config.ShimsDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(shimsDir, 0o755); err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}

	added := 0
	for _, name := range names {
		link := filepath.Join(shimsDir, name)
		before, _ := os.Readlink(link) // "" if it doesn't exist yet
		if err := ensureShim(shimsDir, self, name); err != nil {
			return fmt.Errorf("shimming %q: %w", name, err)
		}
		if before != self {
			fmt.Printf("shimmed %s\n", link)
			added++
		}
	}

	if added == 0 {
		fmt.Printf("already up to date (%d known LSP(s), all shimmed)\n", len(names))
	} else {
		fmt.Printf("added %d shim(s), %d already up to date\n", added, len(names)-added)
	}
	return nil
}

func ensureShim(shimsDir, target, name string) error {
	link := filepath.Join(shimsDir, name)
	existing, err := os.Readlink(link)
	if err == nil {
		if existing == target {
			return nil // already correct
		}
		if err := os.Remove(link); err != nil {
			return err
		}
	}
	return os.Symlink(target, link)
}

func loadEngine() (container.Engine, error) {
	root, err := config.LoadRoot()
	if err != nil {
		return container.Engine{}, err
	}
	return container.New(root.OCIEngine), nil
}

func cmdUp(args []string) error {
	project, err := parseProjectOnly("up", args)
	if err != nil {
		return err
	}
	name, err := naming.UniversalContainer(project)
	if err != nil {
		return err
	}
	composePath, err := config.UniversalComposePath()
	if err != nil {
		return err
	}
	engine, err := loadEngine()
	if err != nil {
		return err
	}
	fmt.Printf("starting universal container %q for %s\n", name, project)
	return engine.ComposeUp(composePath, name, project)
}

func cmdDown(args []string) error {
	project, err := parseProjectOnly("down", args)
	if err != nil {
		return err
	}
	name, err := naming.UniversalContainer(project)
	if err != nil {
		return err
	}
	composePath, err := config.UniversalComposePath()
	if err != nil {
		return err
	}
	engine, err := loadEngine()
	if err != nil {
		return err
	}
	fmt.Printf("stopping universal container %q for %s\n", name, project)
	return engine.ComposeDown(composePath, name, project)
}

// cmdStatus reports the universal container for the project and the
// routes that apply to it. By default only the project's own routes are
// listed (the universal table can be long and is one `cat` away); --all
// lists every route the shim would resolve - the universal
// definitions.toml table with the project's .lsp-adapter.toml layered on
// top. A name the project does not define is not an error either way: it
// falls back to the universal table, which is what makes the universal
// environment usable with no per-project setup.
func cmdStatus(args []string) error {
	all := false
	rest := make([]string, 0, len(args))
	for _, a := range args {
		if a == "--all" || a == "-a" {
			all = true
			continue
		}
		rest = append(rest, a)
	}
	project, err := parseProjectOnly("status", rest)
	if err != nil {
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

	// One engine query per distinct container, however many routes share it.
	cache := map[string]string{}
	state := func(name string) string {
		if s, ok := cache[name]; ok {
			return s
		}
		s := "stopped"
		if pid, err := engine.PID(name); err == nil {
			s = fmt.Sprintf("running (pid %d)", pid)
		}
		cache[name] = s
		return s
	}
	return printStatus(os.Stdout, statusInput{
		Project:   project,
		Universal: universal,
		All:       all,
		Routes:    routes,
		ShimsDir:  shimsDir,
		Self:      self,
		State:     state,
		Readlink:  os.Readlink,
	})
}

// statusInput is everything printStatus needs, with the two things that
// touch the outside world (the container engine and the shims dir)
// injected so the layout can be tested without either.
type statusInput struct {
	Project   string
	Universal string // computed universal container name for Project
	All       bool   // also list the universal table's routes
	Routes    []config.SourcedRoute
	ShimsDir  string
	Self      string                            // path this binary's shims should point at
	State     func(container string) string     // "running (pid N)" / "stopped"
	Readlink  func(path string) (string, error) // os.Readlink
}

func printStatus(w io.Writer, in statusInput) error {
	fmt.Fprintf(w, "project:   %s\nuniversal: %s (%s)\n", in.Project, in.Universal, in.State(in.Universal))

	// Without --all the universal rows are hidden, but not their problems:
	// a universal LSP added to definitions.toml with no `sync` yet would
	// otherwise fail with nothing here hinting at why.
	var shown []config.SourcedRoute
	hidden, hiddenBroken := 0, 0
	for _, r := range in.Routes {
		if in.All || r.Source == config.SourceProject {
			shown = append(shown, r)
			continue
		}
		hidden++
		if shimState(in, r.Name) != "ok" {
			hiddenBroken++
		}
	}

	fmt.Fprintln(w)
	if len(shown) == 0 {
		fmt.Fprintln(w, "no project-specific routes")
	} else {
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		if in.All {
			fmt.Fprintln(tw, "NAME\tFROM\tCONTAINER\tMOUNT\tSTATE\tSHIM")
		} else {
			fmt.Fprintln(tw, "NAME\tCONTAINER\tMOUNT\tSTATE\tSHIM")
		}
		for _, r := range shown {
			stateOf := r.Container
			if r.Container == config.UniversalKeyword {
				stateOf = in.Universal
			}
			from := ""
			if in.All {
				from = r.Source + "\t"
			}
			fmt.Fprintf(tw, "%s\t%s%s\t%s\t%s\t%s\n",
				r.Name, from, r.Container, r.ResolveMount(in.Project),
				in.State(stateOf), shimState(in, r.Name))
		}
		if err := tw.Flush(); err != nil {
			return err
		}
	}

	if hidden > 0 {
		fmt.Fprintf(w, "\n+ %d universal route(s) (--all to list)", hidden)
		if hiddenBroken > 0 {
			fmt.Fprintf(w, "; %d shim(s) missing or stale - run `lsp-adapter sync`", hiddenBroken)
		}
		fmt.Fprintln(w)
	}
	return nil
}

// shimState says whether the shims-dir symlink for name exists and points
// at this very binary - a link left over from an older install location
// would still "exist" but run the wrong lsp-adapter.
func shimState(in statusInput, name string) string {
	target, err := in.Readlink(filepath.Join(in.ShimsDir, name))
	switch {
	case err != nil:
		return "missing (run `lsp-adapter sync`)"
	case target != in.Self:
		return "stale (run `lsp-adapter sync`)"
	default:
		return "ok"
	}
}

// cmdRun execs the given editor command with PATH prefixed by the shims
// dir and LSP_ADAPTER_PROJECT_ROOT set to the resolved project root. The
// "--" before the command is optional; --project is only recognized
// before the command, never inside its own arguments.
// It intentionally replaces the current process (execve) rather than
// fork/exec-and-wait: no lsp-adapter process is left running as a parent,
// so there is nothing to leave behind or leak as a zombie once the editor
// itself exits.
func cmdRun(args []string) error {
	project, rest, err := parseProjectFlag(args)
	if err != nil {
		return err
	}
	// allow an optional "--" separator before the command
	if len(rest) > 0 && rest[0] == "--" {
		rest = rest[1:]
	}
	if len(rest) == 0 {
		return errors.New("usage: lsp-adapter run [--project DIR] [--] <editor> [args...]")
	}

	shimsDir, err := config.ShimsDir()
	if err != nil {
		return err
	}

	editorPath, err := exec.LookPath(rest[0])
	if err != nil {
		return fmt.Errorf("resolving %q: %w", rest[0], err)
	}

	return syscall.Exec(editorPath, rest, editorEnv(os.Environ(), shimsDir, project))
}

// editorEnv returns env as the editor should see it: the shims dir at the
// front of PATH, and LSP_ADAPTER_PROJECT_ROOT set to project.
//
// An inherited project root has to be replaced, not just followed by a
// new one: a `run` started from inside another one (say, from a terminal
// in the editor) inherits the outer project's root, and when a name
// appears twice in an environment, programs see the FIRST entry - so the
// shims would keep working on the outer project. PATH likewise gets the
// shims dir only once, however deeply `run` is nested.
func editorEnv(env []string, shimsDir, project string) []string {
	const rootKey = "LSP_ADAPTER_PROJECT_ROOT="
	front := shimsDir + string(os.PathListSeparator)
	pathSet := false
	out := make([]string, 0, len(env)+2)
	for _, kv := range env {
		switch {
		case strings.HasPrefix(kv, rootKey):
			continue // replaced below
		case strings.HasPrefix(kv, "PATH="):
			if !pathSet {
				pathSet = true
				if rest := kv[len("PATH="):]; rest == shimsDir || strings.HasPrefix(rest, front) {
					out = append(out, kv) // already there
				} else {
					out = append(out, "PATH="+front+rest)
				}
			}
			continue
		}
		out = append(out, kv)
	}
	if !pathSet {
		out = append(out, "PATH="+shimsDir)
	}
	return append(out, rootKey+project)
}

// cmdClean removes every cached out-of-project file materialized by the
// shim's matcache package (see internal/matcache) - the whole
// /tmp/lsp-adapter-cache tree, for every container, not scoped to any one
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
// binary, so "which lsp-adapter am I actually running" is a real question.
func cmdVersion(args []string) error {
	if err := noArgs("version", args); err != nil {
		return err
	}
	fmt.Println(versionString())
	return nil
}

// versionString reads what the Go toolchain stamped into the binary: the
// VCS revision (plus a +dirty mark for uncommitted changes) for a `go
// build` inside the repo, else the module version (`go install ...@vX`).
func versionString() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "lsp-adapter (no build info)"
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
	if rev != "" {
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
	return fmt.Sprintf("lsp-adapter %s (%s)", version, info.GoVersion)
}

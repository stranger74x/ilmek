// Package cli implements lsp-adapter's own command surface (init, shim, up,
// down, status, launch) - everything that happens when the binary is
// invoked as "lsp-adapter" rather than under one of its symlinked LSP
// names. On purpose this package never automatically starts or stops
// project-specific containers: only the universal environment gets a
// managed lifecycle (up/down); a project's own compose.yaml is entirely
// its own business.
package cli

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"lsp-adapter/internal/config"
	"lsp-adapter/internal/container"
	"lsp-adapter/internal/matcache"
	"lsp-adapter/internal/naming"
)

func Run(args []string) int {
	if len(args) == 0 {
		printUsage()
		return 1
	}
	cmd, rest := args[0], args[1:]
	var err error
	switch cmd {
	case "init":
		err = cmdInit()
	case "shim":
		err = cmdShim(rest)
	case "sync":
		err = cmdSync(rest)
	case "up":
		err = cmdUp(rest)
	case "down":
		err = cmdDown(rest)
	case "status":
		err = cmdStatus(rest)
	case "launch":
		err = cmdLaunch(rest) // on success this never returns (execve)
	case "clean":
		err = cmdClean()
	case "help", "-h", "--help":
		printUsage()
		return 0
	default:
		fmt.Fprintf(os.Stderr, "lsp-adapter: unknown command %q\n\n", cmd)
		printUsage()
		return 1
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "lsp-adapter: %v\n", err)
		return 1
	}
	return 0
}

func printUsage() {
	fmt.Fprint(os.Stderr, `lsp-adapter - transparent podman-exec LSP bridge

Usage:
  lsp-adapter init                          create ~/.config/lsp-adapter and shims for known LSPs
  lsp-adapter shim <binary-name>             add/refresh a single shim symlink (for project-only LSPs)
  lsp-adapter sync [--project DIR]           create any shim missing for the project's declared LSPs
  lsp-adapter up      [--project DIR]        start the universal container for a project
  lsp-adapter down    [--project DIR]        stop the universal container for a project
  lsp-adapter status  [--project DIR]        show the universal container's computed name/state
  lsp-adapter launch  [--project DIR] -- CMD [ARGS...]
                                              exec CMD with PATH/LSP_ADAPTER_PROJECT_ROOT set up
  lsp-adapter clean                          remove all cached out-of-project files (/tmp/lsp-adapter-cache)
`)
}

// parseProjectFlag pulls an optional "--project DIR" (or defaults to cwd)
// off args, returning the resolved absolute project root and whatever args
// remain. Scanning stops at the first "--": everything from there on
// belongs to the command being launched, so a "--project" appearing after
// it is passed through untouched instead of being swallowed. The "--"
// itself stays in the returned args for the caller to interpret.
func parseProjectFlag(args []string) (string, []string, error) {
	project := ""
	rest := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		if args[i] == "--" {
			rest = append(rest, args[i:]...)
			break
		}
		if args[i] == "--project" {
			if i+1 >= len(args) {
				return "", nil, errors.New("--project requires a value")
			}
			project = args[i+1]
			i++
			continue
		}
		rest = append(rest, args[i])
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
	return abs, rest, nil
}

func cmdInit() error {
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
	if _, err := os.Stat(rootPath); os.IsNotExist(err) {
		if err := os.WriteFile(rootPath, []byte(defaultRootConfig), 0o644); err != nil {
			return err
		}
		fmt.Println("wrote", rootPath)
	}

	defsPath, err := config.DefinitionsPath()
	if err != nil {
		return err
	}
	if _, err := os.Stat(defsPath); os.IsNotExist(err) {
		if err := os.WriteFile(defsPath, []byte(defaultDefinitions), 0o644); err != nil {
			return err
		}
		fmt.Println("wrote", defsPath)
	}

	composePath, err := config.UniversalComposePath()
	if err != nil {
		return err
	}
	if _, err := os.Stat(composePath); os.IsNotExist(err) {
		if err := os.WriteFile(composePath, []byte(defaultUniversalCompose), 0o644); err != nil {
			return err
		}
		fmt.Println("wrote", composePath)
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

func cmdShim(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: lsp-adapter shim <binary-name>")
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
	if err := ensureShim(shimsDir, self, args[0]); err != nil {
		return err
	}
	fmt.Printf("shimmed %s -> %s\n", filepath.Join(shimsDir, args[0]), self)
	return nil
}

// cmdSync fills in any shim missing for what this project's config
// actually declares - the universal table plus (if present) the current
// project's own .lsp-adapter.toml - instead of the caller manually
// running `lsp-adapter shim <name>` once per new entry. Existing shims
// that already point at this binary are left untouched and not reported;
// only what actually changed is printed.
func cmdSync(args []string) error {
	project, _, err := parseProjectFlag(args)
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
	project, _, err := parseProjectFlag(args)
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
	project, _, err := parseProjectFlag(args)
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

func cmdStatus(args []string) error {
	project, _, err := parseProjectFlag(args)
	if err != nil {
		return err
	}
	name, err := naming.UniversalContainer(project)
	if err != nil {
		return err
	}
	engine, err := loadEngine()
	if err != nil {
		return err
	}
	state := "stopped"
	if pid, err := engine.PID(name); err == nil {
		state = fmt.Sprintf("running (pid %d)", pid)
	}
	fmt.Printf("project:   %s\ncontainer: %s\nstate:     %s\n", project, name, state)
	return nil
}

// cmdLaunch execs the given editor command with PATH prefixed by the
// shims dir and LSP_ADAPTER_PROJECT_ROOT set to the resolved project root.
// It intentionally replaces the current process (execve) rather than
// fork/exec-and-wait: no lsp-adapter process is left running as a parent,
// so there is nothing to leave behind or leak as a zombie once the editor
// itself exits.
func cmdLaunch(args []string) error {
	project, rest, err := parseProjectFlag(args)
	if err != nil {
		return err
	}
	// allow an optional "--" separator before the command
	if len(rest) > 0 && rest[0] == "--" {
		rest = rest[1:]
	}
	if len(rest) == 0 {
		return errors.New("usage: lsp-adapter launch [--project DIR] -- <editor> [args...]")
	}

	shimsDir, err := config.ShimsDir()
	if err != nil {
		return err
	}

	editorPath, err := exec.LookPath(rest[0])
	if err != nil {
		return fmt.Errorf("resolving %q: %w", rest[0], err)
	}

	env := os.Environ()
	env = append(env, "LSP_ADAPTER_PROJECT_ROOT="+project)
	env = setPathPrepend(env, shimsDir)

	return syscall.Exec(editorPath, rest, env)
}

// setPathPrepend returns env with PATH set to shimsDir:<existing PATH>,
// replacing any existing PATH entry (there should be exactly one).
func setPathPrepend(env []string, shimsDir string) []string {
	found := false
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		if len(kv) >= 5 && kv[:5] == "PATH=" {
			out = append(out, "PATH="+shimsDir+string(os.PathListSeparator)+kv[5:])
			found = true
			continue
		}
		out = append(out, kv)
	}
	if !found {
		out = append(out, "PATH="+shimsDir)
	}
	return out
}

// cmdClean removes every cached out-of-project file materialized by the
// shim's matcache package (see internal/matcache) - the whole
// /tmp/lsp-adapter-cache tree, for every container, not scoped to any one
// project. There's no automatic eviction by design (cached files are tiny
// and a stale one costs nothing beyond re-running this), so this is the
// explicit "clean up after I'm done for now" sweep.
func cmdClean() error {
	path, err := matcache.CleanAll()
	if err != nil {
		return fmt.Errorf("removing %s: %w", path, err)
	}
	fmt.Printf("removed %s\n", path)
	return nil
}

package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/stranger74x/ilmek/internal/agent"
	"github.com/stranger74x/ilmek/internal/config"
	"github.com/stranger74x/ilmek/internal/container"
	"github.com/stranger74x/ilmek/internal/naming"
)

func cmdDoctor(args []string) error {
	found, err := parseProjectOnly("doctor", args)
	if err != nil {
		return err
	}

	var failures, warnings int
	ok := func(format string, a ...any) {
		fmt.Printf("[ok]   "+format+"\n", a...)
	}
	warn := func(format string, a ...any) {
		warnings++
		fmt.Printf("[warn] "+format+"\n", a...)
	}
	fail := func(format string, a ...any) {
		failures++
		fmt.Printf("[fail] "+format+"\n", a...)
	}
	info := func(format string, a ...any) {
		fmt.Printf("[info] "+format+"\n", a...)
	}

	// 0. Binary version and host platform (useful for bug reports).
	info("%s (%s/%s)", versionString(), runtime.GOOS, runtime.GOARCH)

	// 1. Embedded agents.
	if agent.HasEmbedded() {
		ok("embedded Linux agents present")
	} else {
		warn("no embedded agents (unsupported build; use `make build` or a release binary)")
	}

	// 2. Config directory.
	cfgDir, err := config.Dir()
	if err != nil {
		return err
	}
	initialized, err := isConfigDirInitialized(cfgDir)
	if err != nil {
		fail("%s: %v", cfgDir, err)
		return fmt.Errorf("doctor: %d issue(s) found", failures)
	}
	if !initialized {
		fail("%s is not set up: run `ilmek setup` first", cfgDir)
		return fmt.Errorf("doctor: %d issue(s) found", failures)
	}
	ok("config dir: %s", cfgDir)

	// 3. Root config + engine + compose.
	root, err := config.LoadRoot()
	if err != nil {
		fail("config.toml: %v", err)
		return fmt.Errorf("doctor: %d issue(s) found", failures)
	}
	ok("oci_engine = %q", root.OCIEngine)
	switch {
	case root.ConfigVersion == 0:
		warn("config.toml has no config_version (current is %d); export fresh defaults with `ilmek setup --to <dir>` to compare layouts, or run `ilmek setup --diff`", config.CurrentConfigVersion)
	case root.ConfigVersion < config.CurrentConfigVersion:
		warn("config_version = %d is older than %d (layout or schema changed); export fresh defaults with `ilmek setup --to <dir>` for a directory diff, or run `ilmek setup --diff`", root.ConfigVersion, config.CurrentConfigVersion)
	case root.ConfigVersion > config.CurrentConfigVersion:
		info("config_version = %d (newer than this binary's %d)", root.ConfigVersion, config.CurrentConfigVersion)
	default:
		ok("config_version = %d", root.ConfigVersion)
	}
	engine := container.New(root.OCIEngine)

	engineOK := false
	if ver, err := engine.Version(); err != nil {
		fail("engine: %v", err)
	} else {
		ok("engine: %s", ver)
		engineOK = true
	}

	if ver, err := engine.ComposeVersion(); err != nil {
		fail("compose: %v", err)
	} else {
		ok("compose: %s", ver)
	}

	// 4. Universal definitions + compose + image freshness.
	univRoutes, univErr := config.LoadUniversal()
	if univErr != nil {
		fail("definitions.toml: %v", univErr)
	} else {
		ok("definitions.toml: %d universal LSP(s)", len(univRoutes))
	}

	composePath, err := config.UniversalComposePath()
	if err == nil {
		if composeData, err := os.ReadFile(composePath); errors.Is(err, fs.ErrNotExist) { //nolint:gosec // G304
			warn("universal-compose.yaml missing (export a fresh copy with `ilmek setup --to <dir> core`)")
		} else if err != nil {
			fail("universal-compose.yaml: %v", err)
		} else if engineOK {
			checkDoctorUniversalImage(engine, string(composeData), ok, warn, info)
		}
	}

	// 5. Project config + shims. If definitions.toml already failed to load,
	// skip ResolveSourced/LoadFormatRules so the same syntax error is not
	// reported and counted three times.
	var (
		routes   []config.SourcedRoute
		routeErr error
		fmtRules []config.FormatRule
		fmtErr   error
	)
	if univErr == nil {
		routes, routeErr = config.ResolveSourced(found.Root)
		if routeErr != nil {
			fail("project routes: %v", routeErr)
		}
		fmtRules, fmtErr = config.LoadFormatRules(found.Root)
		if fmtErr != nil {
			fail("project formatters: %v", fmtErr)
		}
	} else {
		routeErr = univErr
		fmtErr = univErr
	}

	if routeErr == nil {
		names := make([]string, len(routes))
		for i, r := range routes {
			names[i] = r.Name
		}
		checkDoctorShims(names, ok, warn)
	}

	// 6. Containers + in-container binary availability.
	if engineOK && routeErr == nil {
		univName, nameErr := naming.UniversalContainer(found.Root)
		binsByContainer := map[string]map[string]bool{}
		addBin := func(c, b string) {
			if binsByContainer[c] == nil {
				binsByContainer[c] = map[string]bool{}
			}
			binsByContainer[c][b] = true
		}

		for _, r := range routes {
			if r.Container == config.UniversalKeyword {
				if nameErr != nil {
					fail("route %s: %v", r.Name, nameErr)
					continue
				}
				addBin(univName, r.Name)
				continue
			}
			cName, err := r.ResolveContainer(found.Root)
			if err != nil {
				fail("route %s: %v", r.Name, err)
				continue
			}
			addBin(cName, r.Name)
		}
		if fmtErr == nil {
			for _, rule := range fmtRules {
				var cName string
				if rule.Container == config.UniversalKeyword {
					if nameErr != nil {
						fail("formatter %s: %v", rule.Section, nameErr)
						continue
					}
					cName = univName
				} else {
					var err error
					cName, err = rule.ResolveContainer(found.Root)
					if err != nil {
						fail("formatter %s: %v", rule.Section, err)
						continue
					}
				}
				for _, step := range rule.Steps {
					if len(step) > 0 && step[0] != "" {
						addBin(cName, step[0])
					}
				}
			}
		}

		containers := make([]string, 0, len(binsByContainer))
		for c := range binsByContainer {
			containers = append(containers, c)
		}
		sort.Strings(containers)

		for _, c := range containers {
			pid, err := engine.PID(c)
			if err != nil {
				info("container %s: not running", c)
				continue
			}
			ok("container %s: running (PID %d)", c, pid)
			bins := make([]string, 0, len(binsByContainer[c]))
			for b := range binsByContainer[c] {
				bins = append(bins, b)
			}
			sort.Strings(bins)
			present, err := engine.HasBinaries(c, bins)
			if err != nil {
				warn("  could not check binaries in %s: %v", c, err)
				continue
			}
			var missing []string
			for _, b := range bins {
				if !present[b] {
					missing = append(missing, b)
				}
			}
			if len(missing) == 0 {
				ok("  all %d routed binary(ies) found on PATH in %s", len(bins), c)
			} else {
				fail("  missing on PATH in %s: %s", c, strings.Join(missing, ", "))
			}
		}
	}

	if failures > 0 {
		return fmt.Errorf("doctor: %d issue(s) found (%d warning(s))", failures, warnings)
	}
	if warnings > 0 {
		fmt.Printf("doctor: no failures (%d warning(s))\n", warnings)
	} else {
		fmt.Println("doctor: everything looks good")
	}
	return nil
}

func checkDoctorUniversalImage(engine container.Engine, composeText string, ok, warn, info func(string, ...any)) {
	cfPath, err := config.UniversalContainerfilePath()
	if err != nil {
		return
	}
	data, err := os.ReadFile(cfPath) //nolint:gosec // G304
	if errors.Is(err, fs.ErrNotExist) || !composeReferencesUniversalImage(composeText) {
		info("universal image: custom (auto-build disabled)")
		return
	}
	if err != nil {
		warn("universal/Containerfile: %v", err)
		return
	}
	sum := sha256.Sum256(data)
	want := hex.EncodeToString(sum[:])[:16]
	have, err := engine.ImageLabel(container.DefaultUniversalImage, container.UniversalRecipeLabel)
	if err != nil || have != want {
		warn("universal image %s needs build (run `ilmek up`)", container.DefaultUniversalImage)
		return
	}
	ok("universal image %s up to date (%s)", container.DefaultUniversalImage, want)
}

func checkDoctorShims(names []string, ok, warn func(string, ...any)) {
	shimsDir, err := config.ShimsDir()
	if err != nil {
		warn("shims dir: %v", err)
		return
	}
	self, _ := os.Executable()
	var missing, stale []string
	for _, name := range names {
		p := filepath.Join(shimsDir, shimFileName(name))
		fi, err := os.Lstat(p)
		if err != nil {
			missing = append(missing, name)
			continue
		}
		if runtime.GOOS == "windows" {
			if self != "" && hardlinkShimState(shimsDir, self, shimFileName(name)) != "ok" {
				stale = append(stale, name)
			}
			continue
		}
		if fi.Mode()&os.ModeSymlink == 0 {
			stale = append(stale, name)
			continue
		}
		if target, err := os.Readlink(p); err != nil || (self != "" && target != self) {
			stale = append(stale, name)
		}
	}
	if len(missing) == 0 && len(stale) == 0 {
		ok("shims: %d/%d up to date in %s", len(names), len(names), shimsDir)
		return
	}
	if len(missing) > 0 {
		warn("shims missing (%s): run `ilmek sync`", strings.Join(missing, ", "))
	}
	if len(stale) > 0 {
		warn("shims stale or not pointing to this binary (%s): run `ilmek sync`", strings.Join(stale, ", "))
	}
}

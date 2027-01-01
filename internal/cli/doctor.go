package cli

import (
	"context"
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
	"sync"
	"time"

	"github.com/stranger74x/ilmek/internal/agent"
	"github.com/stranger74x/ilmek/internal/broker"
	"github.com/stranger74x/ilmek/internal/config"
	"github.com/stranger74x/ilmek/internal/container"
	"github.com/stranger74x/ilmek/internal/naming"
)

var doctorProbeTimeout = 15 * time.Second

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

	// Run engine version, compose version, and universal image check in parallel
	// (each spawns an external CLI process).
	probeCtx, cancelProbes := context.WithTimeout(context.Background(), doctorProbeTimeout)
	defer cancelProbes()

	var (
		engVer     string
		engErr     error
		composeVer string
		composeErr error
		composeStr string
		composeRdE error
		hasCompose bool
	)
	if composePath, err := config.UniversalComposePath(); err == nil {
		hasCompose = true
		var composeData []byte
		composeData, composeRdE = os.ReadFile(composePath) //nolint:gosec // G304
		if composeRdE == nil {
			composeStr = string(composeData)
		}
	}

	var (
		imgStatus string // "ok", "warn", "info", ""
		imgMsg    string
		initWG    sync.WaitGroup
	)
	if !engine.UsingBroker() {
		initWG.Add(2)
		go func() {
			defer initWG.Done()
			engVer, engErr = engine.VersionContext(probeCtx)
		}()
		go func() {
			defer initWG.Done()
			composeVer, composeErr = engine.ComposeVersionContext(probeCtx)
		}()
		if hasCompose && composeRdE == nil {
			initWG.Add(1)
			go func() {
				defer initWG.Done()
				imgStatus, imgMsg = probeDoctorUniversalImage(probeCtx, engine, composeStr)
			}()
		}
	}

	// 4. Universal definitions + project config + shims (local disk I/O runs
	// while the engine subprocesses above execute).
	univRoutes, univErr := config.LoadUniversal()
	var (
		routes   []config.SourcedRoute
		routeErr error
		fmtRules []config.FormatRule
		fmtErr   error
	)
	if univErr == nil {
		routes, routeErr = config.ResolveSourced(found.Root)
		fmtRules, fmtErr = config.LoadFormatRules(found.Root)
	} else {
		routeErr = univErr
		fmtErr = univErr
	}

	initWG.Wait()

	engineOK := false
	if engine.UsingBroker() {
		if err := broker.Ping(probeCtx, engine.BrokerSocket); err == nil {
			ok("broker: %s", engine.BrokerSocket)
			engineOK = true
		} else {
			fail("broker: cannot connect to %s (start `ilmek broker` on the host): %v", engine.BrokerSocket, err)
		}
		info("compose: skipped in broker mode (lifecycle commands run on the host)")
	} else {
		if engErr != nil {
			fail("engine: %v", engErr)
		} else {
			ok("engine: %s", engVer)
			engineOK = true
		}

		if composeErr != nil {
			fail("compose: %v", composeErr)
		} else {
			ok("compose: %s", composeVer)
		}
		if sock, err := broker.DefaultSocketPath(); err == nil && broker.SocketExists(sock) {
			info("broker socket present at %s (unused; local engine %q found)", sock, engine.Bin)
		}
	}

	if univErr != nil {
		fail("definitions.toml: %v", univErr)
	} else {
		ok("definitions.toml: %d universal LSP(s)", len(univRoutes))
	}

	if hasCompose {
		if errors.Is(composeRdE, fs.ErrNotExist) {
			warn("universal-compose.yaml missing (export a fresh copy with `ilmek setup --to <dir> core`)")
		} else if composeRdE != nil {
			fail("universal-compose.yaml: %v", composeRdE)
		} else if engineOK {
			switch imgStatus {
			case "ok":
				ok("%s", imgMsg)
			case "warn":
				warn("%s", imgMsg)
			case "info":
				info("%s", imgMsg)
			}
		}
	}

	// 5. Project config + shims.
	if univErr == nil {
		if routeErr != nil {
			fail("project routes: %v", routeErr)
		}
		if fmtErr != nil {
			fail("project formatters: %v", fmtErr)
		}
	}

	if routeErr == nil {
		names := make([]string, len(routes))
		for i, r := range routes {
			names[i] = r.Name
		}
		checkDoctorShims(names, ok, warn)
	}

	// 6. Containers + in-container binary availability (probed concurrently,
	// printed in deterministic sorted order).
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

		type containerCheck struct {
			name    string
			pid     int
			pidErr  error
			bins    []string
			present map[string]bool
			binErr  error
		}
		ctrCtx, cancelCtr := context.WithTimeout(context.Background(), doctorProbeTimeout)
		defer cancelCtr()
		results := make([]containerCheck, len(containers))
		var ctrWG sync.WaitGroup
		for i, c := range containers {
			bins := make([]string, 0, len(binsByContainer[c]))
			for b := range binsByContainer[c] {
				bins = append(bins, b)
			}
			sort.Strings(bins)
			results[i] = containerCheck{name: c, bins: bins}
			ctrWG.Add(1)
			go func(idx int) {
				defer ctrWG.Done()
				rc := &results[idx]
				rc.pid, rc.pidErr = engine.PIDContext(ctrCtx, rc.name)
				if rc.pidErr == nil {
					rc.present, rc.binErr = engine.HasBinariesContext(ctrCtx, rc.name, rc.bins)
				}
			}(i)
		}
		ctrWG.Wait()

		for _, rc := range results {
			if rc.pidErr != nil {
				if errors.Is(rc.pidErr, context.DeadlineExceeded) {
					warn("container %s: status check timed out", rc.name)
				} else {
					info("container %s: not running", rc.name)
				}
				continue
			}
			ok("container %s: running (PID %d)", rc.name, rc.pid)
			if rc.binErr != nil {
				warn("  could not check binaries in %s: %v", rc.name, rc.binErr)
				continue
			}
			var missing []string
			for _, b := range rc.bins {
				if !rc.present[b] {
					missing = append(missing, b)
				}
			}
			if len(missing) == 0 {
				ok("  all %d routed binary(ies) found on PATH in %s", len(rc.bins), rc.name)
			} else {
				fail("  missing on PATH in %s: %s", rc.name, strings.Join(missing, ", "))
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

func probeDoctorUniversalImage(ctx context.Context, engine container.Engine, composeText string) (level, msg string) {
	cfPath, err := config.UniversalContainerfilePath()
	if err != nil {
		return "", ""
	}
	data, err := os.ReadFile(cfPath) //nolint:gosec // G304
	if errors.Is(err, fs.ErrNotExist) || !composeReferencesUniversalImage(composeText) {
		return "info", "universal image: custom (auto-build disabled)"
	}
	if err != nil {
		return "warn", fmt.Sprintf("universal/Containerfile: %v", err)
	}
	sum := sha256.Sum256(data)
	want := hex.EncodeToString(sum[:])[:16]
	have, err := engine.ImageLabelContext(ctx, container.DefaultUniversalImage, container.UniversalRecipeLabel)
	if err != nil || have != want {
		return "warn", fmt.Sprintf("universal image %s needs build (run `ilmek up`)", container.DefaultUniversalImage)
	}
	return "ok", fmt.Sprintf("universal image %s up to date (%s)", container.DefaultUniversalImage, want)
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

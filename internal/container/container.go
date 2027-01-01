// Package container is a thin wrapper around whatever OCI engine the user
// configured (podman by default, docker also supported since the CLI
// surface is compatible enough for the handful of commands used here).
package container

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/stranger74x/ilmek/internal/broker"
)

// BrokerEnvVar overrides broker transport selection:
//   - unset: use local engine if on PATH; otherwise auto-use default broker socket if present
//   - "0", "off", or "none": force direct local engine
//   - any other path: force broker mode at that Unix socket path
const BrokerEnvVar = "ILMEK_BROKER"

// DefaultUniversalImage is the local tag built from ~/.config/ilmek/universal/Containerfile
// and injected as ILMEK_UNIVERSAL_IMAGE into universal-compose.yaml.
const DefaultUniversalImage = "localhost/ilmek-universal:local"

// UniversalRecipeLabel is the OCI image label storing the truncated sha256 of
// universal/Containerfile so `ilmek up` only rebuilds when it changes.
const UniversalRecipeLabel = "ilmek.recipe"

// ErrEngineMissing is what an error is (errors.Is) when the container engine
// program itself cannot be run: not installed, or not in the PATH of this
// process. It is not a container that is stopped, and the way to tell a person
// what to do about it is a different one.
var ErrEngineMissing = errors.New("container engine not found")

// ErrBrokerUnavailable is what an error is (errors.Is) when broker mode is
// active but the host broker socket cannot be reached.
var ErrBrokerUnavailable = broker.ErrUnavailable

// missing turns the error of running the engine program into ErrEngineMissing
// when the program was not there to run, and leaves any other error alone.
func (e Engine) missing(err error) error { return e.missingBin(e.Bin, err) }

func (e Engine) missingBin(bin string, err error) error {
	if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: %q is not installed, or not in the PATH of this program (oci_engine in config.toml says which engine to use)", ErrEngineMissing, bin)
	}
	return err
}

type Engine struct {
	Bin          string // "podman" or "docker"
	BrokerSocket string // non-empty when routing runtime ops through `ilmek broker`
}

func New(bin string) Engine {
	if bin == "" {
		bin = "podman"
	}
	return Engine{
		Bin:          bin,
		BrokerSocket: resolveBrokerSocket(bin),
	}
}

// NewDirect creates an Engine that always invokes the local OCI engine binary
// directly, ignoring ILMEK_BROKER.
func NewDirect(bin string) Engine {
	if bin == "" {
		bin = "podman"
	}
	return Engine{Bin: bin}
}

// NewBroker creates an Engine that routes runtime operations through the host
// broker listening at socketPath.
func NewBroker(socketPath string) Engine {
	return Engine{Bin: "podman", BrokerSocket: socketPath}
}

// UsingBroker reports whether this Engine routes runtime operations through
// `ilmek broker`.
func (e Engine) UsingBroker() bool { return e.BrokerSocket != "" }

func resolveBrokerSocket(bin string) string {
	if raw, ok := os.LookupEnv(BrokerEnvVar); ok {
		v := strings.TrimSpace(raw)
		if v == "" || strings.EqualFold(v, "0") || strings.EqualFold(v, "off") || strings.EqualFold(v, "none") {
			return ""
		}
		return v
	}
	// Only auto-fallback to the default broker socket for standard OCI engine
	// names ("podman"/"docker") when absent on PATH — never hijack explicit
	// binary paths or custom test engine names.
	if bin != "podman" && bin != "docker" {
		return ""
	}
	if _, err := exec.LookPath(bin); err == nil {
		return ""
	}
	if sock, err := broker.DefaultSocketPath(); err == nil && broker.SocketExists(sock) {
		return sock
	}
	return ""
}

// PID returns the top-level PID of the given running container, as seen
// from the host PID namespace. Used only to check whether a container is
// running (see IsRunning) and for `ilmek status`.
func (e Engine) PID(containerName string) (int, error) {
	return e.PIDContext(context.Background(), containerName)
}

// PIDContext is PID bounded by ctx.
func (e Engine) PIDContext(ctx context.Context, containerName string) (int, error) {
	if e.BrokerSocket != "" {
		res, err := broker.Client{SocketPath: e.BrokerSocket}.Inspect(ctx, containerName, false)
		if err != nil {
			if errors.Is(err, broker.ErrEngineMissing) {
				return 0, fmt.Errorf("%w: %w", ErrEngineMissing, err)
			}
			return 0, fmt.Errorf("broker inspect %s: %w", containerName, err)
		}
		if !res.Running || res.PID <= 0 {
			return 0, fmt.Errorf("container %s is not running (status %s, PID %d)", containerName, res.Status, res.PID)
		}
		return res.PID, nil
	}
	cmd := exec.CommandContext(ctx, e.Bin, "inspect", "--format", "{{.State.Status}} {{.State.Pid}}", "--type", "container", containerName) //nolint:gosec // G204: running the user's own container engine is what this tool does
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		if m := e.missing(err); errors.Is(m, ErrEngineMissing) {
			return 0, m
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return 0, fmt.Errorf("%s inspect %s: %w", e.Bin, containerName, ctxErr)
		}
		return 0, fmt.Errorf("%s inspect %s: %w", e.Bin, containerName, wrapStderr(err))
	}
	return parseInspectPID(containerName, string(out))
}

func parseInspectPID(containerName, raw string) (int, error) {
	fields := strings.Fields(raw)
	switch len(fields) {
	case 2:
		status, pidStr := fields[0], fields[1]
		pid, err := strconv.Atoi(pidStr)
		if err != nil {
			return 0, fmt.Errorf("unexpected PID output %q for container %s", strings.TrimSpace(raw), containerName)
		}
		if status != "running" {
			return 0, fmt.Errorf("container %s is not running (status %s, PID %d)", containerName, status, pid)
		}
		if pid <= 0 {
			return 0, fmt.Errorf("container %s is not running (PID %d)", containerName, pid)
		}
		return pid, nil
	case 1:
		// Legacy / simple-fake single-number output.
		pid, err := strconv.Atoi(fields[0])
		if err != nil {
			return 0, fmt.Errorf("unexpected PID output %q for container %s", strings.TrimSpace(raw), containerName)
		}
		if pid <= 0 {
			return 0, fmt.Errorf("container %s is not running (PID %d)", containerName, pid)
		}
		return pid, nil
	default:
		return 0, fmt.Errorf("unexpected PID output %q for container %s", strings.TrimSpace(raw), containerName)
	}
}

// IsRunning reports whether containerName currently exists and is running.
func (e Engine) IsRunning(containerName string) bool {
	_, err := e.PID(containerName)
	return err == nil
}

// Version returns the first line of `<engine> --version`.
func (e Engine) Version() (string, error) {
	return e.VersionContext(context.Background())
}

// VersionContext is Version bounded by ctx.
func (e Engine) VersionContext(ctx context.Context) (string, error) {
	cmd := exec.CommandContext(ctx, e.Bin, "--version") //nolint:gosec // G204: running the user's own container engine
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		if m := e.missing(err); errors.Is(m, ErrEngineMissing) {
			return "", m
		}
		return "", fmt.Errorf("%s --version: %w", e.Bin, wrapStderr(err))
	}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, ">>>>") {
			return line, nil
		}
	}
	return strings.TrimSpace(string(out)), nil
}

// ComposeVersion returns the first line of `<compose> version`.
func (e Engine) ComposeVersion() (string, error) {
	return e.ComposeVersionContext(context.Background())
}

// ComposeVersionContext is ComposeVersion bounded by ctx.
func (e Engine) ComposeVersionContext(ctx context.Context) (string, error) {
	base := e.composeBin()
	argv := append(append([]string(nil), base...), "version")
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // G204: running the user's own compose tool
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		if m := e.missingBin(argv[0], err); errors.Is(m, ErrEngineMissing) {
			return "", m
		}
		return "", fmt.Errorf("%s version: %w", strings.Join(base, " "), wrapStderr(err))
	}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, ">>>>") {
			return line, nil
		}
	}
	return strings.TrimSpace(string(out)), nil
}

// ImageLabel returns the value of labelKey on local image, or "" if absent.
func (e Engine) ImageLabel(image, labelKey string) (string, error) {
	return e.ImageLabelContext(context.Background(), image, labelKey)
}

// ImageLabelContext is ImageLabel bounded by ctx.
func (e Engine) ImageLabelContext(ctx context.Context, image, labelKey string) (string, error) {
	labelFmt := fmt.Sprintf("{{if .Config}}{{with .Config.Labels}}{{index . %q}}{{end}}{{end}}", labelKey)
	cmd := exec.CommandContext(ctx, e.Bin, "image", "inspect", "-f", labelFmt, image) //nolint:gosec // G204
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		if m := e.missing(err); errors.Is(m, ErrEngineMissing) {
			return "", m
		}
		return "", err
	}
	val := strings.TrimSpace(string(out))
	if val == "<no value>" {
		return "", nil
	}
	return val, nil
}

// HasBinaries checks which of bins are executable on PATH inside a running
// container in a single exec call.
func (e Engine) HasBinaries(containerName string, bins []string) (map[string]bool, error) {
	return e.HasBinariesContext(context.Background(), containerName, bins)
}

// HasBinariesContext is HasBinaries bounded by ctx.
func (e Engine) HasBinariesContext(ctx context.Context, containerName string, bins []string) (map[string]bool, error) {
	found := make(map[string]bool, len(bins))
	if len(bins) == 0 {
		return found, nil
	}
	if e.BrokerSocket != "" {
		return e.hasBinariesViaBroker(ctx, containerName, bins)
	}
	// Use `if` so a missing final binary never makes the for-loop exit non-zero,
	// pass `--` so leading dashes aren't parsed as options, and require a slash
	// in `command -v` output so shell builtins (echo, test, kill) don't count as
	// executables on PATH.
	argv := []string{
		"exec", containerName, "sh", "-c",
		`for b in "$@"; do if p=$(command -v -- "$b" 2>/dev/null); then case "$p" in */*) printf '%s\n' "$b" ;; esac; fi; done`,
		"_",
	}
	argv = append(argv, bins...)
	cmd := exec.CommandContext(ctx, e.Bin, argv...) //nolint:gosec // G204: bins passed as positional args, not interpolated
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		if m := e.missing(err); errors.Is(m, ErrEngineMissing) {
			return nil, m
		}
		return nil, fmt.Errorf("%s exec %s: %w", e.Bin, containerName, wrapStderr(err))
	}
	for _, line := range strings.Split(string(out), "\n") {
		if b := strings.TrimSpace(line); b != "" {
			found[b] = true
		}
	}
	return found, nil
}

func (e Engine) hasBinariesViaBroker(ctx context.Context, containerName string, bins []string) (map[string]bool, error) {
	argv := []string{
		"sh", "-c",
		`for b in "$@"; do if p=$(command -v -- "$b" 2>/dev/null); then case "$p" in */*) printf '%s\n' "$b" ;; esac; fi; done`,
		"_",
	}
	argv = append(argv, bins...)
	stream, err := broker.Client{SocketPath: e.BrokerSocket}.StartExec(ctx, containerName, "", argv)
	if err != nil {
		if errors.Is(err, broker.ErrEngineMissing) {
			return nil, fmt.Errorf("%w: %w", ErrEngineMissing, err)
		}
		return nil, fmt.Errorf("broker exec %s: %w", containerName, err)
	}
	stop := context.AfterFunc(ctx, func() {
		_ = stream.Kill()
		_ = stream.Close()
	})
	defer stop()
	_ = stream.Stdin.Close()
	var stdout, stderr bytes.Buffer
	errDone := make(chan struct{})
	go func() {
		defer close(errDone)
		_, _ = stderr.ReadFrom(stream.Stderr)
	}()
	_, _ = stdout.ReadFrom(stream.Stdout)
	<-errDone
	code, waitErr := stream.Wait()
	if ctx.Err() != nil {
		return nil, fmt.Errorf("broker exec %s: %w", containerName, ctx.Err())
	}
	if waitErr != nil {
		return nil, fmt.Errorf("broker exec %s: %w", containerName, waitErr)
	}
	if code != 0 {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return nil, fmt.Errorf("broker exec %s: exit status %d: %s", containerName, code, msg)
		}
		return nil, fmt.Errorf("broker exec %s: exit status %d", containerName, code)
	}
	found := make(map[string]bool, len(bins))
	for _, line := range strings.Split(stdout.String(), "\n") {
		if b := strings.TrimSpace(line); b != "" {
			found[b] = true
		}
	}
	return found, nil
}

// EnsureImage builds image from containerfile (using its parent directory as
// build context) if no local image with labelKey=<sha256[:16]> exists yet.
// Build output is shown only on failure, and a replaced image is removed by ID.
func (e Engine) EnsureImage(image, labelKey, containerfile string) error {
	data, err := os.ReadFile(containerfile) //nolint:gosec // G304: caller passes the user's own universal Containerfile
	if err != nil {
		return err
	}
	sum := sha256.Sum256(data)
	want := hex.EncodeToString(sum[:])[:16]

	// Inspect both image ID and recipe label in a single engine call.
	var oldID string
	inspectFmt := fmt.Sprintf("{{.Id}}\n{{if .Config}}{{with .Config.Labels}}{{index . %q}}{{end}}{{end}}", labelKey)
	if out, err := exec.Command(e.Bin, "image", "inspect", "-f", inspectFmt, image).Output(); err != nil { //nolint:gosec // G204
		if m := e.missing(err); errors.Is(m, ErrEngineMissing) {
			return m
		}
	} else {
		idLine, labelLine, _ := strings.Cut(string(out), "\n")
		oldID = strings.TrimSpace(idLine)
		have := strings.TrimSpace(labelLine)
		if have == want {
			return nil
		}
	}

	fmt.Printf("building %s (%s)...\n", image, want)
	buildCmd := exec.Command(e.Bin, "build", //nolint:gosec // G204
		"--label", labelKey+"="+want,
		"-t", image,
		"-f", containerfile,
		filepath.Dir(containerfile),
	)
	buildOut, err := buildCmd.CombinedOutput()
	if err != nil {
		if m := e.missing(err); errors.Is(m, ErrEngineMissing) {
			return m
		}
		if len(buildOut) > 0 {
			_, _ = os.Stderr.Write(buildOut)
		}
		return fmt.Errorf("%s build %s failed (%w)", e.Bin, image, err)
	}

	if newIDOut, err := exec.Command(e.Bin, "image", "inspect", "-f", "{{.Id}}", image).Output(); err == nil { //nolint:gosec // G204
		newID := strings.TrimSpace(string(newIDOut))
		if oldID != "" && oldID != newID {
			_ = exec.Command(e.Bin, "rmi", oldID).Run() //nolint:gosec // G204: best-effort cleanup of replaced image
		}
	}
	fmt.Printf("built %s\n", image)
	return nil
}

// composeBin returns the argv prefix for a compose invocation, preferring the
// engine's own built-in compose subcommand ("podman compose") which is
// what modern podman ships; callers needing podman-compose specifically can
// set ILMEK_COMPOSE_BIN.
func (e Engine) composeBin() []string {
	if fields := strings.Fields(os.Getenv("ILMEK_COMPOSE_BIN")); len(fields) > 0 {
		return fields
	}
	return []string{e.Bin, "compose"}
}

// ComposeUp starts (or ensures running) the service defined in
// composeFiles (the first is the base, later ones are merged over it by the
// compose engine), using containerName as both the compose project name and
// the injected ILMEK_CONTAINER_NAME so the compose file can pin
// container_name to it, and projectRoot injected as
// ILMEK_PROJECT_ROOT for the bind-mount source.
// ILMEK_PROJECT_NAME (projectRoot's own basename) is injected too,
// for compose files that mount the project under a project-named
// subdirectory (e.g. /workspaces/${ILMEK_PROJECT_NAME}) instead of a
// flat path shared by every project - this must resolve to exactly the
// same value as Route.ResolveMount's "{name}" substitution, since both
// sides need to agree on where the project actually ends up inside the
// container.
func (e Engine) ComposeUp(composeFiles []string, containerName, projectRoot string) error {
	return e.compose(composeFiles, containerName, projectRoot, "up", "-d")
}

// ComposeDown tears down the compose project started by ComposeUp.
func (e Engine) ComposeDown(composeFiles []string, containerName, projectRoot string) error {
	return e.compose(composeFiles, containerName, projectRoot, "down")
}

// compose runs one compose subcommand for composeFiles as project
// containerName, with the ILMEK_* variables the compose file
// can refer to. Up and down share it so they can never disagree about them.
func (e Engine) compose(composeFiles []string, containerName, projectRoot string, sub ...string) error {
	argv := e.composeBin()
	for _, f := range composeFiles { // later files add to the earlier ones
		argv = append(argv, "-f", f)
	}
	argv = append(argv, "-p", containerName)
	argv = append(argv, sub...)
	cmd := exec.Command(argv[0], argv[1:]...) //nolint:gosec // G204: running the user's own compose tool is what this tool does
	cmd.Env = append(os.Environ(),
		"ILMEK_CONTAINER_NAME="+containerName,
		"ILMEK_PROJECT_ROOT="+projectRoot,
		"ILMEK_PROJECT_NAME="+filepath.Base(filepath.Clean(projectRoot)),
		"ILMEK_UNIVERSAL_IMAGE="+DefaultUniversalImage,
	)
	cmd.Env = append(cmd.Env, composeUserEnv()...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	err := e.missingBin(argv[0], cmd.Run())
	if err != nil && !errors.Is(err, ErrEngineMissing) {
		// The tool printed its own reasons above; without this the last line
		// would be a bare "exit status 125" that says nothing about what failed.
		return fmt.Errorf("%s failed (%w): its own output is above", strings.Join(e.composeBin(), " "), err)
	}
	return err
}

func wrapStderr(err error) error {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if msg := bytes.TrimSpace(ee.Stderr); len(msg) > 0 {
			return fmt.Errorf("%w: %s", err, msg) // %w: callers can still ask for the exit code
		}
	}
	return err
}

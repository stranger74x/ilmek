// Package container is a thin wrapper around whatever OCI engine the user
// configured (podman by default, docker also supported since the CLI
// surface is compatible enough for the handful of commands used here).
package container

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// ErrEngineMissing is what an error is (errors.Is) when the container engine
// program itself cannot be run: not installed, or not in the PATH of this
// process. It is not a container that is stopped, and the way to tell a person
// what to do about it is a different one.
var ErrEngineMissing = errors.New("container engine not found")

// missing turns the error of running the engine program into ErrEngineMissing
// when the program was not there to run, and leaves any other error alone.
func (e Engine) missing(err error) error {
	if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: %q is not installed, or not in the PATH of this program (oci_engine in config.toml says which engine to use)", ErrEngineMissing, e.Bin)
	}
	return err
}

type Engine struct {
	Bin string // "podman" or "docker"
}

func New(bin string) Engine {
	if bin == "" {
		bin = "podman"
	}
	return Engine{Bin: bin}
}

// PID returns the top-level PID of the given running container, as seen
// from the host PID namespace. Used only to check whether a container is
// running (see IsRunning) and for `ilmek status`.
func (e Engine) PID(containerName string) (int, error) {
	out, err := exec.Command(e.Bin, "inspect", "--format", "{{.State.Pid}}", containerName).Output() //nolint:gosec // G204: running the user's own container engine is what this tool does
	if err != nil {
		if m := e.missing(err); errors.Is(m, ErrEngineMissing) {
			return 0, m
		}
		return 0, fmt.Errorf("%s inspect %s: %w", e.Bin, containerName, wrapStderr(err))
	}
	s := strings.TrimSpace(string(out))
	var pid int
	if _, err := fmt.Sscanf(s, "%d", &pid); err != nil {
		return 0, fmt.Errorf("unexpected PID output %q for container %s", s, containerName)
	}
	if pid <= 0 {
		return 0, fmt.Errorf("container %s is not running (PID %d)", containerName, pid)
	}
	return pid, nil
}

// IsRunning reports whether containerName currently exists and is running.
func (e Engine) IsRunning(containerName string) bool {
	_, err := e.PID(containerName)
	return err == nil
}

// composeBin returns the argv prefix for a compose invocation, preferring the
// engine's own built-in compose subcommand ("podman compose") which is
// what modern podman ships; callers needing podman-compose specifically can
// set ILMEK_COMPOSE_BIN.
func (e Engine) composeBin() []string {
	if v := os.Getenv("ILMEK_COMPOSE_BIN"); v != "" {
		return strings.Fields(v)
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
		// For compose files that run the container as the caller (docker has
		// no keep-id): user: "${ILMEK_UID}:${ILMEK_GID}".
		"ILMEK_UID="+strconv.Itoa(os.Getuid()),
		"ILMEK_GID="+strconv.Itoa(os.Getgid()),
	)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	err := e.missing(cmd.Run())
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
		return fmt.Errorf("%w: %s", err, bytes.TrimSpace(ee.Stderr)) // %w: callers can still ask for the exit code
	}
	return err
}

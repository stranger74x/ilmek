// Package container is a thin wrapper around whatever OCI engine the user
// configured (podman by default, docker also supported since the CLI
// surface is compatible enough for the handful of commands used here).
package container

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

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
// running (see IsRunning) and for `lsp-adapter status`.
func (e Engine) PID(containerName string) (int, error) {
	out, err := exec.Command(e.Bin, "inspect", "--format", "{{.State.Pid}}", containerName).Output()
	if err != nil {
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

// composeCmd returns the argv for a compose invocation, preferring the
// engine's own built-in compose subcommand ("podman compose") which is
// what modern podman ships; callers needing podman-compose specifically can
// set LSP_ADAPTER_COMPOSE_BIN.
func (e Engine) composeBin() []string {
	if v := os.Getenv("LSP_ADAPTER_COMPOSE_BIN"); v != "" {
		return strings.Fields(v)
	}
	return []string{e.Bin, "compose"}
}

// ComposeUp starts (or ensures running) the service defined in
// composeFile, using containerName as both the compose project name and
// the injected LSP_ADAPTER_CONTAINER_NAME so the compose file can pin
// container_name to it, and projectRoot injected as
// LSP_ADAPTER_PROJECT_ROOT for the bind-mount source.
// ComposeUp starts (or ensures running) the service defined in
// composeFile, using containerName as both the compose project name and
// the injected LSP_ADAPTER_CONTAINER_NAME so the compose file can pin
// container_name to it, and projectRoot injected as
// LSP_ADAPTER_PROJECT_ROOT for the bind-mount source.
// LSP_ADAPTER_PROJECT_NAME (projectRoot's own basename) is injected too,
// for compose files that mount the project under a project-named
// subdirectory (e.g. /workspace/${LSP_ADAPTER_PROJECT_NAME}) instead of a
// flat path shared by every project - this must resolve to exactly the
// same value as Route.ResolveMount's "{name}" substitution, since both
// sides need to agree on where the project actually ends up inside the
// container.
func (e Engine) ComposeUp(composeFile, containerName, projectRoot string) error {
	argv := append(e.composeBin(),
		"-f", composeFile,
		"-p", containerName,
		"up", "-d",
	)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = append(os.Environ(),
		"LSP_ADAPTER_CONTAINER_NAME="+containerName,
		"LSP_ADAPTER_PROJECT_ROOT="+projectRoot,
		"LSP_ADAPTER_PROJECT_NAME="+filepath.Base(filepath.Clean(projectRoot)),
	)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// ComposeDown tears down the compose project started by ComposeUp.
func (e Engine) ComposeDown(composeFile, containerName, projectRoot string) error {
	argv := append(e.composeBin(),
		"-f", composeFile,
		"-p", containerName,
		"down",
	)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = append(os.Environ(),
		"LSP_ADAPTER_CONTAINER_NAME="+containerName,
		"LSP_ADAPTER_PROJECT_ROOT="+projectRoot,
		"LSP_ADAPTER_PROJECT_NAME="+filepath.Base(filepath.Clean(projectRoot)),
	)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func wrapStderr(err error) error {
	if ee, ok := err.(*exec.ExitError); ok {
		return fmt.Errorf("%s: %s", err, bytes.TrimSpace(ee.Stderr))
	}
	return err
}

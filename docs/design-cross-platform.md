# Design note: Windows and macOS hosts

> **Historical design record (implemented).** This note was written before
> implementation (some sections use present tense for the pre-change Linux-only
> design). For current platform status and install instructions, see
> [Install](install.md) and [Limits](limits.md).

Status: implemented (Linux supported/tested; Windows and macOS experimental
pending real-machine smoke tests). This records what was settled and why.

## Goal

ilmek runs on a Linux host today. The containers are Linux and stay Linux; what
changes is the host the editor and the `ilmek` binary run on. Targets:

| Host | amd64 | arm64 | Status |
|---|---|---|---|
| Linux | yes | yes | supported, tested |
| Windows | yes | yes | built and unit-tested only (experimental) |
| macOS | yes | yes | built and unit-tested only (experimental) |

Containers: Linux, amd64 or arm64. Windows containers are out of scope.
Calling the engine (`podman`/`docker`) is the same on every host. What differs
is process control, paths, the in-container agent, and how shims are made.

## Decisions

### 1. The agent is a separate, embedded program

Today the agent is the same binary as ilmek, copied into the container with
`engine cp <host file>`. That cannot work on a Windows or macOS host (the host
binary is not a Linux ELF), and a host-file copy takes its mode from the host
file system.

- The agent becomes its own program, `cmd/ilmek-agent`, Linux only, built for
  `linux/amd64` and `linux/arm64`. It imports only the standard library and the
  wire protocol, so it is much smaller than ilmek (~2.2 MB uncompressed, ~900 KiB gzipped).
- Both builds are embedded, gzip-compressed, into every ilmek build, **on Linux
  hosts too**. One code path everywhere; the injected file is the same on every
  host; the agent always matches the ilmek that carries it.
- The host-side client and launcher stay portable. The agent's server side
  (process groups, `O_NOFOLLOW`, signals) is Linux-only and is never compiled
  into the host binary.
- Injection streams a tar from memory (`engine cp - container:/tmp`) with an
  explicit mode `0755`. No host file, no dependence on host file modes.
  The remote name stays `ilmek-agent-<12 hex of sha256>`; the hash is of the
  decompressed agent, so the architecture is part of the name implicitly.
- The container's architecture is read with `engine inspect` (image
  architecture), not assumed from the host. An unsupported architecture
  disables the agent with the existing one-line explanation on stderr;
  `format-lsp` reports it in its error.

### 2. Build: tags and `make`, not `go install`

`go install` cannot build the agents first (it runs no generate step), and
`go:embed` needs the files to exist.

- `embed_release.go` (`//go:build release`) embeds the gzip agents;
  `embed_none.go` (`//go:build !release`) embeds nothing.
- Official builds: `make build` builds the agents, then ilmek with
  `-tags release`. No built artifact is committed.
- `go install` and plain `go build` still compile, and produce a binary that is
  loudly marked unsupported: `ilmek version` says so, commands warn on stderr,
  `format-lsp` refuses to run (except in [broker](broker.md) mode, where the
  broker supplies its embedded agent), and LSP shims fall back to `engine cp`.
  The README says to use a release or `make build`.
- Tests that need the real agent skip without the tag; CI runs both ways.

### 3. Host seams (small, isolated, per-OS files)

- Process control: `proc_unix.go` / `proc_windows.go`. Windows has no process
  groups: the `engine exec` child is placed in a Job object with
  kill-on-close, and the grace period's first step is a hard kill.
- `ilmek run`: Unix keeps `exec`. Windows spawns the editor with inherited
  stdio, waits and forwards the exit code (an `ilmek` process stays alive as
  its parent; documented).
- Cache root: `os.TempDir()`, not `/tmp` (`%LOCALAPPDATA%\Temp\ilmek-cache` on
  Windows).
- Directories: Windows keeps config in `%APPDATA%\ilmek` and puts shims under
  `%LOCALAPPDATA%\ilmek\shims` (shims are machine-specific and must not roam).
  macOS keeps `~/.config/ilmek`. Linux is unchanged.

### 4. Shims on Windows are hardlinks

Unix and macOS keep symlinks. On Windows `sync` hardlinks `ilmek.exe` as
`<name>.exe`; `argv[0]` dispatch strips `.exe` case-insensitively.

- If linking fails (another volume, a file system without hardlinks) it copies
  and says so. Same volume and NTFS/ReFS are recommended.
- A stale shim is a complete older ilmek with its own agent, not a broken one.
  `status` detects it with `os.SameFile` (falling back to SHA-256 content
  comparison for copy-fallback shims) and warns; `sync` relinks. A running
  executable cannot be deleted, only renamed, so `sync` renames the old shim to
  `<name>.exe.old`, links the new one, and removes old leftovers next time.

### 5. Host paths: a flavor, not `GOOS`

A new package `internal/hostpath` holds pure functions parameterized by a
flavor (`posix` or `windows`), so the Windows logic is unit-tested on Linux.

- Host paths are kept in normalized URI-path form internally
  (`/C:/Users/x/proj`, decoded from `rootUri` via `url.Parse` + `filepath.Abs`,
  with `:` kept unescaped); native form is used only at the file system edge.
- Prefix matching folds case on Windows and macOS; it stays segment-aware.
- `rootPath` and command-line arguments accept `C:\...` forms. Unsupported
  with a clear error: UNC, `\\?\`, `\\wsl$`, drive-relative paths. 8.3 short
  names are not resolved.
- Cache paths: on the Windows flavor, container names that cannot be a Windows
  file name are escaped deterministically and the escaping is reversed on the
  way back; the POSIX layout is unchanged. On case-insensitive hosts a
  differently-cased sibling already in the cache directory is an error for that
  file, never a silently wrong one.
- Container naming: the project path is canonicalized (`EvalSymlinks`, drive
  letter) and the name hash is taken over its case fold on Windows and macOS
  only. Linux names do not change.

### 6. Smaller items

- Config files: the parser accepts a UTF-8 BOM and CRLF; `down`'s "exactly what
  `up` wrote" comparison normalizes them first. ilmek writes LF.
- Compose templates: long-form bind mounts (`type: bind`, `read_only: true`)
  because `C:\x:/...` is ambiguous in the short form. The user and ownership
  settings (`keep-id`, `ILMEK_UID`, which is -1 on Windows) get per-OS variants
  once tried on real machines. Until then the universal environment on
  Windows and macOS is documented as experimental.
- `up` preflight: warn when the project is outside the engine's shared paths,
  and say so plainly when the VM or machine is not running.
- Docker becomes first class here: Docker Desktop is the common engine on
  Windows and macOS, and the code path has only ever been tested with podman.
- `format-lsp` and CRLF buffers need a test: a formatter in a Linux container
  may return LF, which would make the line diff replace every line.
- `SECURITY.md`: the agent now comes from the host binary's embedded copy; the
  Windows cache relies on the per-user `%LOCALAPPDATA%\Temp` ACL instead of a
  mode and owner check.
- Editors running inside WSL are Linux hosts: use the Linux build.

## Order of work

Each step is a series of small changes; each builds and passes the tests alone.

1. Agent split and embedding (all hosts, Linux first). Behavior on Linux is
   unchanged.
2. Host seams and `hostpath`, plus a CI gate that cross-builds and vets every
   target. Behavior on Linux is unchanged.
3. Windows: shims, `run`, paths, CRLF/BOM, templates, preflight, docs.
4. macOS: canonicalization and case folding, docs (experimental).
5. Release: build matrix, archives and checksums, platform table in the README,
   Gatekeeper and SmartScreen notes.

## Not decided here / follow-up

- Per-OS compose and ownership settings (needs an experiment matrix: podman
  machine and Docker Desktop, on macOS and Windows; the VM compose template is
  marked experimental in the meantime).
- `up` preflight checks (warning when a project is outside the engine's shared
  paths, and detecting a stopped VM / podman machine — deferred until tested on
  real Windows/macOS engine setups).
- How to test with real containers on Windows and macOS (hosted runners cannot
  run Linux containers; nested virtualization is needed in a VM).
- Release version number.

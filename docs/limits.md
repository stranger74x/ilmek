# Not done / deliberately left out

- **No in-container extension host or full language plugins — by design.**
  ilmek speaks only plain LSP (and optional `format-lsp`) so editors with a
  built-in generic LSP client (Helix, Neovim, Emacs, Kate, and Zed for regular
  LSPs) work with zero plugins; where an editor lacks a generic stdio LSP client
  or custom LSP registration, minimal host-side companions (`ilmek-vscode`,
  `ilmek-zed`) fill only that gap. If you want VS Code-style in-container
  extensions (GUI test runners, panel widgets, remote extension hosts), use Dev
  Containers instead.
- **Windows and macOS hosts are experimental** (containers are always Linux,
  `amd64` or `arm64`; Windows containers are out of scope). Both host targets
  cross-compile and pass unit/flavor tests, but real-container behavior on
  Docker Desktop / podman machine has not yet been smoke-tested on physical
  Windows or macOS hardware. On Windows: `ilmek run` spawns the editor and
  waits (Windows has no `execve`, so one `ilmek.exe` parent stays alive);
  UNC (`\\server\share`), extended-length (`\\?\`), `\\wsl$`, drive-relative
  (`C:foo`), and 8.3 short paths are unsupported.
- **No automatic host LSP fallback — by design.** Shims always route to
  declared containers and fail loudly if a project has no route for that binary,
  rather than silently falling back to a host-installed language server. To work
  on a host-only project without containers, open your editor without
  `ilmek run`, use per-project editor settings (such as `.zed/settings.json`),
  or use `ilmek-vscode` (which only starts routed servers).
- **No diagnostics or linters (`[X.lint]` is out of scope)** — `format-lsp`
  only formats, and does not do incremental sync or range formatting (a buffer
  is sent whole). Unlike formatting, CLI linters have no uniform stdout
  contract; for linting, route a native linter LSP (such as
  `golangci-lint-langserver` or `ruff`) or `efm-langserver` inside your
  container via a normal ilmek shim.
- **Daemonless by default (opt-in stateless broker only for sandboxed editors).**
  In normal host usage, every session (every shim, every agent) is its own OS
  process that starts and ends with the editor's request — no shared LSP state,
  nothing to go stale, and the OS cleans up on exit or crash. For editors that
  themselves run inside a sandbox (such as a hardened Flatpak) without
  `podman`/`docker` on `PATH`, an optional host-side `ilmek broker` provides a
  narrow, stateless 4-RPC Unix socket transport (see [Host broker](broker.md)).
  New features are still built inside the process-per-session model.
- No env-var expansion in `definitions.toml`/`.ilmek.toml` beyond
  what is documented in [Configuration](configuration.md).
- Docker support (`oci_engine = "docker"`, `setup --engine docker`) is
  exercised in CI preset smoke tests, while rootless Podman on Linux remains
  the primary daily-driver target.
- The `Content-Type` header is dropped when a message is re-framed (only
  `Content-Length` is written); in practice no implementation sends
  anything but UTF-8.
- The agent is only used for LSP sessions on a Linux container with an
  executable `/tmp`; anywhere else the (slower) `podman cp` path is the
  whole story. It is exercised against real containers in `make test-live` as
  well as fake engines, though not against every OCI runtime.
- A foreign (outside-project) reference to a *directory* is refused (only
  regular files are materialized), so an editor asked to open one just
  gets the cache path back with no file behind it.
- **DAP (debugging) is out of scope**, deliberately. Unlike LSP,
  a debugger's `launch`/`attach` configuration is an arbitrary,
  debugger-specific JSON blob with no structural anchor equivalent to
  `file://`, so the URI-rewriting approach ([Paths and messages](paths.md)) doesn't carry over
  cleanly. Every debugger this project would plausibly route to (dlv,
  gdb, lldb, pdb) already has a complete, independent interactive CLI -
  `podman exec -it <container> dlv debug ./cmd/x` gets the full
  debugging experience with zero protocol translation needed. Kept
  outside ilmek's scope on purpose, not a gap waiting to be
  filled.
- Argument rewriting only handles paths that are host-rooted and passed to
  the shim directly (as a whole argument, or as a `--flag=<path>` value).
  It can't help a path that never reaches the container at all, such as a
  host path inside a configuration file the server reads.

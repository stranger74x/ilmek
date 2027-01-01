# Troubleshooting and debugging

When a language server or formatter does not behave as expected, start with
ilmek's built-in diagnostics:

```sh
ilmek doctor                 # checks engine, compose, config, shims, and in-container binaries
ilmek status --all           # shows resolved project root, containers, routes, and formatters
ilmek clean                  # clears cached out-of-project files (<tempdir>/ilmek-cache)
ILMEK_DEBUG=1 ilmek run hx . # traces routing, URI rewrites, and agent fetches on stderr
```

## Common issues

| Symptom | Likely cause | Fix |
|---|---|---|
| Host LSP launched instead of container LSP | Shims missing, or editor didn't inherit shims `PATH` | Run `ilmek sync`, launch via `ilmek run <editor>`, or use explicit shim paths for GUI editors (see [Editor setup](editors.md)). |
| Single-instance GUI editor (Zed / VS Code) ignores `ilmek run` | An existing window was already open without shims on `PATH` | Close existing windows before `ilmek run`, or configure explicit shim paths / `ilmek-vscode`. |
| `"container <name> is not running"` | Project or universal container is stopped | Start it (`make dev-up`, `just dev-up`, or `ilmek up`) and restart LSPs in your editor. |
| Binary missing in container | Routed LSP or formatter is not on `PATH` inside the container | Run `ilmek doctor` to list missing binaries; rebuild/update the container image. |
| Wrong project detected | Unexpected `.ilmek.toml` or `.git` marker above your folder | Check `ilmek status` — ilmek walks up to the nearest `.ilmek.toml` or `.git` (see [Projects](projects.md)). |
| Error: no workspace folder | Editor opened a single file with no folder (`initialize` had no root) | Open a project folder instead of a standalone file. |
| Stale jump-to-definition file | Dependency or stdlib changed inside the container mid-session | Run `ilmek clean` to clear `<tempdir>/ilmek-cache` (cached files are re-fetched on demand). |
| `config_version` warning in `ilmek doctor` | Binary defaults changed layout/schema since initial `ilmek setup` | Export fresh defaults with `ilmek setup --to /tmp/ilmek-new` and compare directories (see [Configuration](configuration.md)). |
| Broker unreachable in sandboxed editor | `ilmek broker` is not running on the host, or socket path is not exposed | Start `ilmek broker` on the host, verify the socket mount or `ILMEK_BROKER=<path>`, and run `ilmek doctor` (which pings the live socket). See [Host broker](broker.md). |
| Need to isolate an agent fetch issue | Suspected in-container agent problem during out-of-project fetches | Set `ILMEK_NO_AGENT=1` to force the engine `cp` / broker `fetch_file` fallback, or `ILMEK_BROKER=off` to bypass auto-detected broker sockets. |

## Live session tracing (`ILMEK_DEBUG=1`)

When everything is running but something behaves oddly — a jump lands on the
wrong file, a server exits unexpectedly, or a path looks wrong — enable debug
tracing:

```sh
ILMEK_DEBUG=1 ilmek run hx .
```

(In `ilmek-vscode`, set `"ilmek.debug": true` and open **`ilmek: Show Output`**;
in `ilmek-zed`, set `"ILMEK_DEBUG": "1"` under `lsp.ilmek-format.binary.env`
and open `dev: open language server logs`.)

Every shim writes one line per event to stderr, prefixed with
`ilmek[<program>] debug:` (in Helix, open `:log-open` and search for `debug:`):

- Resolved routing (container, project root, mount), whether direct or broker
  transport is used, and exact command executed.
- Every rewritten path in both directions, plus `initialize` fixes
  (`processId`, `rootPath`).
- Every out-of-project file fetched, whether the agent or engine `cp` fetched
  it, and how long it took (and for `ilmek format-lsp`, per-request formatter
  timing and errors).
- How the session ended: which side closed first, and the server's exit code
  (`137` means it was killed).

Only paths and commands are logged — never file or message contents. With
`ILMEK_DEBUG` unset (the default), tracing costs a single boolean check.

## Scope boundary (ilmek vs. container engine)

`ilmek doctor`, `ilmek status --all`, `ilmek clean`, and `ILMEK_DEBUG=1` cover
ilmek-side issues (shims, routing, project discovery, missing in-container
binaries, and cached files).

Engine-level issues — container daemon startup, rootless UID/GID mapping,
SELinux/AppArmor volume labels, or image registry/network errors — belong to
your container engine; consult your Podman or Docker documentation for those.

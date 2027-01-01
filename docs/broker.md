# Host broker for sandboxed editors

Normal host usage of ilmek is completely daemonless: each shim runs
`podman exec` / `docker exec` directly and exits when the editor closes the
session.

When your editor itself runs inside a sandbox — such as a hardened Flatpak or a
containerized editor — it does not have `podman` or `docker` on `PATH`, and
handing it `podman.sock`, `docker.sock`, or `flatpak-spawn` would effectively
break the sandbox. `ilmek broker` solves that by running a small, stateless
host-side Unix domain socket server with a narrow 4-RPC surface.

## Starting the broker

Run `ilmek broker` on the host (for example in a terminal or a user service):

```sh
ilmek broker [--socket PATH] [--engine podman|docker]
```

- `--socket PATH` overrides the socket location (default below).
- `--engine podman|docker` overrides `oci_engine` from `~/.config/ilmek/config.toml`.
- Press `Ctrl-C` or send `SIGTERM` to stop the broker cleanly; active sessions
  receive `SIGTERM` and escalate to `SIGKILL` after 2 s.

### Default socket paths

| Platform | Default socket path | Permissions |
|---|---|---|
| Linux / macOS | `$XDG_RUNTIME_DIR/ilmek/broker.sock` (fallback `<tempdir>/ilmek-<uid>/broker.sock`, e.g. `/tmp/ilmek-<uid>/broker.sock` on Linux) | Mode `0700` dir, `0600` socket (owned by current user) |
| Windows | `%LOCALAPPDATA%\ilmek\broker.sock` (fallback `<TempDir>\ilmek\broker.sock`) | Per-user `%LOCALAPPDATA%` ACLs |

Expose the socket directory (not the host engine socket) into the editor's
sandbox, e.g. for Flatpak:

```sh
flatpak override --user --filesystem=xdg-run/ilmek org.example.Editor
```

## Client discovery and `ILMEK_BROKER`

Inside the sandbox, `ilmek` (and its shims and `ilmek format-lsp`) selects
between the local engine and the broker using `ILMEK_BROKER`:

| `ILMEK_BROKER` value | Behavior |
|---|---|
| Unset | Use local `podman`/`docker` if found on `PATH`; otherwise auto-use the default broker socket if it exists |
| `0`, `off`, or `none` | Force direct local engine (never use the broker) |
| Any path (e.g. `/run/ilmek/broker.sock`) | Force broker mode at that Unix socket path |

## How it works

The broker speaks a framed Unix-socket protocol with **four structured RPCs**
and hardcoded safe engine flags (up to 64 concurrent RPC connections):

1. **`inspect`** — read-only container PID and image architecture check.
2. **`inject_agent`** — streams only the broker's own embedded `ilmek-agent`
   binary into `/tmp` inside the target container.
3. **`fetch_file`** — streams one bounded regular file (up to 64 MiB) or
   reports a symlink target over the socket without writing anything to host
   paths.
4. **`exec`** — runs `<engine> exec -i [-w WORKDIR] <container> <argv...>` with
   no arbitrary engine flags (never `--privileged`, `--user`, `-v`, or `-e`).
   Stdin is buffered through a 4 MiB byte-bounded queue so a slow or closed
   stdin pipe never blocks `SIGTERM`/`SIGKILL` frames or disconnect cleanup.

Everything else stays **inside the editor's sandbox**: reading `.ilmek.toml`
and `definitions.toml`, rewriting `file://` URIs, and writing materialized
cache files under `matcache`. Because the broker supplies its own embedded
`ilmek-agent`, `ilmek format-lsp` works in broker mode even if the sandboxed
`ilmek` binary was built without embedded agents.

## CLI commands in broker mode

- `ilmek status` reports a broker-unreachable error distinctly from a stopped
  container.
- `ilmek doctor` probes the live broker socket (`Ping`) and skips local engine,
  compose, and universal image checks.
- `ilmek up` and `ilmek down` are intentionally refused in broker mode — start
  and stop containers from the host.

## Trust boundary

`ilmek broker` is a major tightening over exposing `podman.sock`/`docker.sock`
(it cannot create containers, bind-mount host paths, pass engine flags, or
write host files), **not** a per-container ACL: any process that can reach
`broker.sock` can `exec` arbitrary `argv`, `inject_agent`, or `fetch_file`
against any running container reachable by the host engine if it knows or
guesses the container name. See [Security](../SECURITY.md) for the full threat
model.

# Clean shutdown and process lifecycle

A plain "forward a signal + `Wait()`" is not enough for an LSP bridge: if a
language server ignores stdin EOF or `SIGTERM`, `cmd.Wait()` can block forever.
ilmek uses a staged escalation sequence instead.

## Escalation sequence

1. **Grace period (5 s):** triggered when the editor closes stdin, the shim
   receives `SIGINT` / `SIGTERM` / `SIGHUP`, or the server's output ends because
   it exited or crashed.
   - If the server exits first, the shim exits immediately with the server's
     exit code without waiting for the editor — so the editor learns the server
     died instead of hanging on an open pipe.
2. **SIGTERM (2 s, Unix only):** if the local `podman exec` / `docker exec`
   child has not exited after the grace period, the shim sends `SIGTERM` to its
   local process group and waits 2 more seconds.
3. **SIGKILL:** if it still has not exited, the shim sends `SIGKILL` to the
   local process group (uncatchable).

*(On Windows, where process groups do not exist, the engine child runs in a Job
object with kill-on-close, and the 5 s grace period escalates directly to a hard
kill without a separate 2 s `SIGTERM` wait.)*

## Broker-mode teardown

When running through [Host broker](broker.md), the shim forwards `SIGTERM` and
`SIGKILL` control frames over the Unix socket instead of signalling a local
child directly. On an unexpected client disconnect (or when `ilmek broker`
itself shuts down), the broker closes the engine child's stdin, sends `SIGTERM`
(or terminates the Windows Job object tree), and escalates to `SIGKILL` after
2 s.

`internal/shim/shim_test.go` simulates a wedged process that ignores both stdin
EOF and `SIGTERM` to verify that teardown completes without deadlocking.

## Normal shutdown vs. editor crash

- **Clean editor exit** (LSP `shutdown`/`exit`, or `SIGTERM`/`SIGINT`/`SIGHUP`):
  the escalation sequence runs in full; closing stdin is enough for nearly every
  real LSP server to exit cleanly on its own.
- **Abrupt editor crash** (without directly `SIGKILL`ing the shim): the kernel
  closes the editor's write end of stdin, delivering EOF to the shim and
  triggering the exact same teardown sequence. If the shim is mid-write to the
  dead editor, the broken-pipe error is caught (`SIGPIPE` is ignored) and starts
  the same countdown.

## Real limits and guaranteed cleanup

- **Remote process inside the container:** killing the local `podman exec` /
  `docker exec` client is not guaranteed by every runtime to kill the remote
  process inside the container if that server ignored stdin EOF. An in-container
  `pkill` was deliberately not added (minimal images often lack `pkill`/`pgrep`,
  and host-side name matching risks killing another project's server).
- **Direct `SIGKILL` to the shim:** no process can trap its own `SIGKILL`. The
  local engine child is reparented to init, and its stdin closes with the shim
  (so the LSP usually still sees EOF and exits).
- **Guaranteed recourse:** stopping the container (`ilmek down` for universal,
  or `make dev-down` for a project container) terminates every process inside
  it cleanly.

On Unix, `ilmek run` uses `exec()`, leaving no parent `ilmek` process behind.
On Windows, `ilmek run` spawns the editor and waits to forward its exit code.

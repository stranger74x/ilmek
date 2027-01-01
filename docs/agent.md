# The in-container agent and the cache

## Fast fetching of out-of-project files (the in-container agent)

Fetching a file with `podman cp` costs one engine process per file: about
60 ms here, and the engine serializes part of that work, so running
copies in parallel barely helps (measured: 45 files took 2.9 s one by
one, 0.9 s with 8 in parallel). A single "go to definition" on a Go
package import returns one location per file of the package, so jumping
to `os` meant a ~3 s wait - and the whole language server's output
stream waits with it.

So an LSP session starts a small **agent inside the container** the first
time it needs a file from outside the project (a session that stays inside
the project, a linter for example, never starts one), and fetches files
through it: a round trip over a pipe instead of a
process per file (45 files: a few milliseconds of work, plus one pipe
hop each). The agent is a small static Linux binary (`cmd/ilmek-agent`)
embedded inside `ilmek` for both `amd64` and `arm64`, started as
`podman exec -i <container> /tmp/ilmek-agent-<hash>`, and it keeps
to the project's principles:

- **Started by the first fetch.** That fetch waits up to 300 ms for the
  agent (starting one took 79 ms here) and then uses `podman cp` instead,
  so the first jump is never held up by a slow start; later fetches never
  wait and use the agent as soon as it is there.
- **Stateless in-container agent.** No sockets, no daemon, no pid files,
  nothing to discover inside the container. In normal direct mode, the complete
  list of what ilmek leaves behind is the cache directory on the host
  (`ilmek clean`) and, in the container, that one injected file. (When using the
  optional host-side [Host broker](broker.md) for sandboxed editors, the broker
  itself runs on a Unix domain socket and handles `InjectAgent`/`Exec` RPCs.)
  The agent process itself lives exactly as long as its stdin: when the shim
  exits - cleanly, or killed - the pipe closes, the agent reads EOF and exits.
  One agent per session; nothing is shared between sessions, so there is nothing
  to discover, to go stale, or to clean up.
- **Nothing to install in the container.** It is a static Linux binary: no
  shell, `cat` or `tar` needed, so it works in a distroless image too.
  Release builds try a warm start first by running
  `/tmp/ilmek-agent-<host-arch-hash>` directly; if that fails (first session in
  a container, or a different architecture), ilmek inspects the container
  image's architecture (`amd64` or `arm64`), unpacks the matching embedded
  agent, and streams it in as a mode-`0755` tar archive (`podman cp -
  <container>:/tmp` or broker `InjectAgent`, which needs nothing in the
  container) as `/tmp/ilmek-agent-<first 12 hex digits of the binary's
  SHA-256>`; every later session just runs it. The name is
  content-addressed, so versions never collide and "is it already
  there?" is simply "does exec work?". That file (~2.1 MB) sits in the
  container's writable layer and goes away with the container. Every
  rebuild would add another one, so an agent removes the copies of older
  builds next to it when it starts (only files named exactly like an
  injected copy, and only older ones; a still-running older agent is
  unaffected, its next session just injects it again).
- **Optional, with a fallback that is always there.** It starts in the
  background, so for the first few hundred milliseconds of a session (and
  whenever it can't start: read-only or `noexec` `/tmp`, another
  architecture, ...) fetches go through `podman cp` as described above. If
  it dies or misbehaves it is dropped for the rest of the session. If it
  can't serve a file, the engine is asked before giving up, so the two
  can never disagree about what is readable. When it can't start at all,
  one line saying why goes to stderr (your editor's log for that language
  server), so the loss of the speed-up is never silent.
  `ILMEK_NO_AGENT=1` turns it off (quietly, on purpose).
- **Untrusted by the host.** The container can replace the agent binary,
  so the shim trusts nothing the agent says: every wait is bounded (a
  wedged agent can't stall the language server's output), response ids
  and sizes are checked, and the shim only ever writes to cache paths it
  computed itself, under the same rules as the engine path (see [Paths and messages](paths.md)).

The protocol is small (`internal/agent/proto/protocol.go`, greeting
`ilmek-agent v3`): a request is `id | kind | length | body`, a response
`id | status | length | bytes` (`OK`, `Err`, or `Timeout`). The agent handles
three request kinds: fetching a file, running a command (a command line, a
directory, a time limit and the input go in; the exit code, stdout and stderr
come out, capped at 4 concurrent runs), and cancelling an in-flight run (no
response). Waits are bounded (`5 s` start, `10 s` copy/fetch). Answers are
matched to requests by id, so one slow command does not hold up another request.
A command that runs over its time is killed together with everything it started,
and when the agent's stdin closes it stops whatever it was running, so nothing
is left behind in the container. An LSP session starts an agent when it first
fetches a file; the formatter server starts one per container for the commands
it runs.

## Cache cleanup

```sh
ilmek clean   # removes <tempdir>/ilmek-cache (e.g. /tmp/ilmek-cache on Linux), across every project/container
```

No automatic eviction (a reboot clears `/tmp` anyway, but you don't have
to wait for one) - run it once whenever a dev session wraps up.

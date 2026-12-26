# Zombie processes and clean shutdown: how much is actually guaranteed?

A plain "forward a signal + Wait()" isn't enough: if the LSP server
doesn't react to its stdin closing or to SIGTERM, `cmd.Wait()` can block
forever (this was the deadlock risk in an earlier Rust attempt at this
same design). The current mechanism escalates in stages:

1. The editor closes stdin (or the shim receives SIGINT, SIGTERM or SIGHUP, which a terminal sends when its window closes), or the
   server's output ends because it exited or crashed → a 5-second grace
   period starts. In the last case the shim exits at once with the
   server's exit code, without waiting for the editor (whose pipe stays
   open, and cannot be interrupted): the editor learns the server is gone
   from the shim's exit, never from a pipe that quietly stays open.
2. If the LSP hasn't exited on its own by then: SIGTERM to the local
   process group, wait 2 more seconds.
3. Still not exited: SIGKILL the process group (uncatchable). This is
   deliberately the last automatic step - see below for why.

`internal/shim/shim_test.go` simulates a "wedged" process that ignores
SIGTERM and never reacts to stdin closing, and verifies the whole chain
completes without deadlocking.

**If the editor shuts down cleanly** (follows the LSP shutdown/exit
protocol, or sends the shim SIGTERM, SIGINT or SIGHUP): the chain above runs in full,
the local `podman exec` process is cleaned up within a few seconds, and
in practice the in-container process along with it - closing its stdin
pipe is enough for essentially every real LSP server to notice and exit on
its own.

**If the editor crashes abruptly** (without directly SIGKILLing the
shim): the write end of the pipe the shim reads stdin from closes along
with the editor, and the kernel delivers that to the shim as EOF - which
triggers the exact same chain as an ordinary "editor closed stdin." No
signal needed. If the server happens to be writing at that moment, the
shim's own write to the dead editor fails; that is caught (SIGPIPE is not
allowed to kill the shim on the spot, which would skip this whole chain)
and starts the same countdown.

**The real limit**: killing the local `podman exec` client is not
guaranteed to also kill the *remote* process it was attached to inside
the container (that depends on how the engine implements exec sessions),
so in the rare case where closing the connection doesn't make the
in-container process exit on its own, it can be left running. An
in-container `pkill <binary-name>` was considered and deliberately not
added: container images vary in whether they even have `pkill`/`pgrep`
installed (a plain Fedora image doesn't), and reaching it from the host
instead would mean matching by name across the *entire host*, which
could just as easily signal an unrelated process from a different
project's container sharing the same LSP name - a worse failure mode
than the orphan it would be fixing. The durable fix for a lingering
in-container process (this or any other cause, including a direct
`SIGKILL` to the shim itself - see below) is simply running
`ilmek down`: stopping the whole container kills every process
inside it together, so the next `down` always guarantees cleanup
regardless of how something got left running.

Separately: if the shim process itself receives a direct `SIGKILL`
(e.g. a session teardown that force-kills the whole process tree), no
process can trap its own SIGKILL and run cleanup code - that's a
fundamental kernel constraint no single-process design gets around. In
that case the local `podman exec` process gets reparented to init; since
its stdin pipe's write end closed along with the shim, the LSP usually
still sees EOF and exits on its own the same way it would for a clean
shutdown. `ilmek down` remains the recourse in the rare case it
doesn't. An external watchdog process could close this gap entirely for
long-running environments, but wasn't judged necessary for this
project's scope.

`run` uses `exec()` on Unix, so it never lingers in the background itself (on
Windows it spawns the editor and waits to forward its exit code).

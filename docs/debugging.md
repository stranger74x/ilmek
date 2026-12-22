# Debugging: `ilmek doctor` and `ILMEK_DEBUG`

Start with `ilmek doctor` to verify the common setup issues (engine, compose,
config, shims, universal image, and whether routed LSP/formatter binaries
actually exist on `PATH` inside running containers).

When everything is running but something behaves oddly - a jump lands on the
wrong file, a server exits, a path looks wrong - start the editor with the
switch on:

```sh
ILMEK_DEBUG=1 ilmek run hx
```

Every shim then writes one line for each thing it does to its stderr, which
Helix keeps in its log (`:log-open` opens it). The lines start with
`ilmek[<program>] debug:`, so `grep 'debug:'` finds them:

- what the shim was set up with (container, project, mount) and the exact
  command it ran;
- each path it rewrote, in both directions, and the two fixes to the
  `initialize` request (`processId`, `rootPath`);
- each file it fetched out of the container, whether the agent or the
  engine did it, and how long it took;
- how the session ended: which side ended first, and the server's exit code
  (137 means it was killed).

Only paths and commands are written, never the contents of messages or files.
With the switch off (the default) it costs one check of a boolean.

## Scope boundary (ilmek vs. container engine)

`ilmek doctor`, `ilmek status --all`, `ilmek clean`, and `ILMEK_DEBUG=1` cover
ilmek-side issues (shims, routing, project discovery, missing in-container
binaries, and cached files). Engine-level issues — container daemon startup,
rootless UID/GID mapping, SELinux/AppArmor volume labels, or image registry
errors — belong to your container engine; consult the Podman or Docker
documentation for those.

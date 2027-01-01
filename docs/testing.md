# Testing

```sh
make test       # before a commit: lint, then the tests with -race
make test V=1   # the same, with all of the tests' output
make lint       # only lint: go vet, gofmt, golangci-lint's linters
```

(All of them run in the dev container, see [Developing ilmek itself](development.md).
With a Go of your own, `go test ./...` runs the same tests.)

Unit tests cover `internal/pathmap`, `internal/hostpath`, `internal/rewrite`,
`internal/framing`, `internal/naming`, `internal/project` (finding the project
from the editor's root), `internal/fmtlsp` and `internal/linediff` (the
formatter server and the edits it sends, including a full round trip over real
pipes), `internal/matcache` (including the agent being injected and used,
falling back and shutting down, against a fake engine), `internal/agent` (the
protocol, and a client facing silent, lying and oversized agents),
`internal/broker` (wire protocol, socket permissions, all 4 RPCs, concurrency
limits, and disconnect escalation), `internal/container`, `internal/config`,
`internal/trace`, `internal/cli` (argument parsing, `status` layout),
`internal/shim`, and root repo checks (`devenv_test.go`, `docs_test.go`,
`makelint_test.go`) - the riskiest parts (path translation, message reframing,
refusing what is not an LSP session, argument rewriting, deadlock/escalation
handling) are what's covered most thoroughly.

Some tests check how the tool behaves, not just single functions, so that a
bug does not have to be spotted by eye. Every `matcache` test also checks
the cache directory when it ends: no odd file names, no empty or
world-readable directories, no leftover temp files, nothing written outside
the cache. A set of realistic language-server messages (log text quoting a
URI, definitions, diagnostics, hostile references, 300-file answers) runs
through the whole pipeline. The parsers that read untrusted or
hand-written input have fuzz tests, which run their seed cases in every
`go test` and can be run longer on demand:

```sh
go test -run '^$' -fuzz '^FuzzBody$' -fuzztime=60s ./internal/rewrite
go test -run '^$' -fuzz '^FuzzReadTarEntry$' -fuzztime=60s ./internal/matcache
go test -run '^$' -fuzz '^FuzzParse$' -fuzztime=60s ./internal/config
go test -run '^$' -fuzz '^FuzzParseFormatSteps$' -fuzztime=60s ./internal/config
go test -run '^$' -fuzz '^FuzzDecodeRun$' -fuzztime=60s ./internal/agent/proto
go test -run '^$' -fuzz '^FuzzDecodeRunResult$' -fuzztime=60s ./internal/agent/proto
go test -run '^$' -fuzz '^FuzzReadMessage$' -fuzztime=60s ./internal/framing
go test -run '^$' -fuzz '^FuzzDiff$' -fuzztime=60s ./internal/linediff
```

(`make fuzz` finds and runs every fuzz test with `FUZZTIME` — default `30s` —
so a new one is never forgotten.
The name is anchored with `^` and `$` because `-fuzz` takes a pattern, and one
that matches two tests, as `FuzzParse` also matches `FuzzParseFormatSteps`,
makes `go test` refuse to run. `FuzzDecodeRunResult` matters most: it reads what
the helper in the container sends back, and the container is not trusted.)

For the agent: it and the plain `podman cp` path must agree on every kind of
file (empty, binary, 3 MB, symlinks, loops, directories, pipes), no agent
process may outlive its session - even when the shim is killed outright -
and only LSP sessions may start one.

There are also **live tests** that run the real code against a real
container instead of stand-ins. They are skipped unless you ask for them, so
a normal `go test` never touches your containers. One command, run on the
host (the output is filtered to stay short; the `live:` lines are the
measurements):

```sh
make test-live
```

It builds the tests and the binary they inject into the container, in the dev
container through the engine, then runs them on the host against that same
container. To test another container: `make test-live TARGET=<name>`. A
failing test shows its reason and the command exits with an error. `CONTAINER_ENGINE`
(default `podman`, see [Choosing Podman vs. Docker](development.md#choosing-podman-vs-docker)) is the only other setting; the
dev container's name, image and mount path are written once, at the top of the
Makefile (compose gets them from there; `.ilmek.toml` has to match, and a test
checks it).

They check that the real `podman cp ... -` output is read correctly (files,
symlinks, directories, missing files), that the agent can be injected and
started in that container, that it returns exactly what `cat` returns, how
much faster it is than `cp`, that it is gone after the session, and that the
cache stays clean. If the agent cannot run there, the test says why.

One more test runs the built `ilmek` the way an editor does, under a
program's name and over pipes to a real `podman exec`, with `cat` as the
"language server" (it hands every message back). It checks the two ends of
a session that the other tests can only imitate: the server is killed while
the editor stays connected (the shim must exit, with a failing code, so the
editor is told), and the editor closes (the shim and server must end). Either
way no server or agent may be left in the container. The server runs in a
directory of its own, made for the test and removed afterwards, which is how
the test finds its own process and never touches anything else.

Additional live tests exercise `ilmek format-lsp` against a real container
(`TestLiveFormat` and `TestLiveFormatMissingContainer` in `live_format_test.go`:
agent injection, formatting speed, killing hung formatters, agent-loss recovery,
and cleanup) and `ilmek broker` end-to-end (`TestLiveBroker` in `live_test.go`:
`Inspect`, `StartExec`, `FetchFile`, `InjectAgent`, and `matcache` over the
Unix socket).

Set `ILMEK_LIVE_DIR` to fetch another directory of the container. To use
another engine, pass `CONTAINER_ENGINE=<engine>` to `make test-live`
(`ILMEK_LIVE_ENGINE` only applies when invoking `./live.test` or `go test`
directly, since `make test-live` sets `ILMEK_LIVE_ENGINE=$(CONTAINER_ENGINE)`).

## CI

GitHub Actions runs both non-release and `-tags release` lint/test suites plus
6-platform cross-compilation checks (`.github/workflows/ci.yml`), and a
weekly/manual Docker smoke workflow for the universal image, all 10 language
presets, and multi-language composition (`.github/workflows/presets-smoke.yml`).

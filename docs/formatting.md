# Formatting through a language server

`ilmek format-lsp` is a small language server that only formats. You
tell the editor to use it for formatting; when you format a file, it sends the
text to the formatter inside the container and gives the editor back only the
lines that changed, so the cursor stays where it was. The design is in
`docs/design-formatter-lsp.md`.

Which formatter runs is in the project's config (`.ilmek.toml`, or the
universal `definitions.toml`), next to the container it runs in. You do not
make a second block: you add a table named after the container's block, with
`.format` at the end, right under it.

```toml
[my-project-dev]
mount = "/workspaces/my-project"
lsps = ["gopls"]
format-timeout = "10s"            # optional; the default is 5s

[my-project-dev.format]
"*.go" = ["goimports"]
"*.py" = ["black", "-q", "--stdin-filename", "{path}", "-"]
```

- The key is a pattern for the file's **name** (not its directory): `*`, `?`
  and `[a-z]` work, `**` does not. A key with a `/` in it is an error.
- The command is a list, never a shell string. It reads the text on standard
  input and prints the result on standard output. `{path}` in an argument is
  the file's path inside the container. It runs in the project's directory
  inside the container.
- **Several commands in a row** (a chain) are a list of commands, one array
  each, in the order they run:

  ```toml
  "*.ts" = [["eslint_d", "--fix-to-stdout", "--stdin"], ["prettier", "--stdin-filepath", "{path}"]]
  ```

  Each command gets the output of the one before as its input, and the last
  one's output is what the editor gets. It is not a shell pipe: each command
  runs to the end before the next starts, so a slow first command is not
  hidden, and a failing one is never missed. If any command fails (exit code,
  not UTF-8, prints nothing for a file that has text), the whole format stops,
  your file is left alone, and the message names which command it was ("step 2
  of 3"). `format-timeout` is for the whole chain, not for each command, and
  `{path}` works in every command. Write the commands over several lines if
  they get long (trailing commas and `#` comments are fine). One command stays
  the plain array above, and a mixture of the two forms is an error.
- If two patterns match one file, that is an error naming both: there is no
  order, and no "more specific" to guess from. A file that no pattern matches
  is an error too.
- A project entry replaces a universal one with the very same pattern.
- A container with formatters and no language servers is written
  `lsps = []`. The table needs the block form (`mount` and `lsps`).
- **A tool that only edits a file in place** (it has no standard-input mode)
  has `{file}` in an argument:

  ```toml
  "*.xyz" = ["xyz-fmt", "-i", "{file}"]
  ```

  The helper in the container writes the text to format into a temporary copy
  **next to the real file**, runs the tool on the copy, reads the copy back as
  the tool's output, and deletes it. So it is one more command like the others,
  and it can be anywhere in a chain. Details that make it predictable:

  - The copy is in the same directory as the file, so the tool finds its config
    exactly as it would for the real file (it walks up from there). Its name is
    `.ilmek-tmp-<random>-<name of the file>`: a fixed prefix, a random part
    so that two formats never meet, and the file's own name at the end so the
    extension is kept. Put `.ilmek-tmp-*` in your project's `.gitignore`
    (it never matches `.ilmek.toml`), so that a `git status` at the very
    moment of a format does not show it.
  - The tool is given the copy's path where `{file}` is, reads nothing on its
    standard input, and what it prints on its standard output is ignored. Its
    exit code and standard error are used as for any command.
  - The copy is readable by its owner only (mode 600), since it can hold an
    unsaved buffer with something in it that is not on disk anywhere else.
  - There is no fallback. If the directory is not writable (a read-only
    mount), the format fails and says so, because a copy in `/tmp` would not
    find your project's config and the result would differ without a word.
  - The copy is removed however the command ends: success, failure, timeout,
    cancel. If the helper itself is killed in between, the next helper that
    starts in that container removes the leftover (only files with that prefix
    that it made itself).
  - The real file is never touched. A name-based rule such as `Dockerfile` or
    `Makefile` will not match the copy's name; a tool that has an option for
    that (`--stdin-filepath {path}`) is better used with standard input. A tool
    that also writes backup files next to its target (`file.orig`) will leave
    them: turn that off in its options.

`ilmek status` shows which formatters are in use for the project
(`--all` adds the universal ones): the pattern, the container and whether it is
running, and the command (a chain is shown with `|` between its commands).
If the formatters cannot be read, it shows the
config error in full, and says none are in use until it is fixed. A misspelled
key in a config file is named with a guess, for example `unknown key "lsp"
... did you mean "lsps"?`.

The editor needs one entry, with no arguments (Helix):

```toml
[language-server.lsp-format]
command = "ilmek"
args = ["format-lsp"]

[[language]]
name = "go"
language-servers = ["lsp-format", "gopls"]
auto-format = true
```

If `languages.toml` already has a `[[language]]` entry for go, change that one
instead of adding a second. A `formatter = ...` line for the language must go:
Helix uses it instead of any language server. For Zed setup (via the minimal
`ilmek-zed` extension), see
[Formatting in Zed](editors.md#formatting-in-zed-ilmek-format-lsp); for VS Code
(`ilmek-vscode` attaches `ilmek format-lsp` automatically), see
[VS Code](editors.md#vs-code).

How it runs: the first format in a container puts a small helper in it (the
same binary as [the agent](agent.md)) and starts it, not before. Later formats cost
one round trip through a pipe instead of one `podman exec` each. If the helper
cannot be put there (a read-only container, a `noexec` `/tmp`) you get the
reason as the error: there is no quiet, slower fallback. If it dies, the next
format starts another. A formatter that runs over its time is killed together
with everything it started, and so is one that is still running when the
editor goes away.

When something goes wrong, the file is left alone and the editor gets a
message: the formatter failed (the start of what it printed on stderr), it took
too long, no pattern (or two) matched the file, the file is outside the
project, or the container is not running. With `ILMEK_DEBUG=1` the Helix
log (`:log-open`, then search for `format-lsp`) shows how long each format
took.

Limits: one project per server process, as for shims; and one run of the
formatter per request, so a very slow formatter holds up only its own file.

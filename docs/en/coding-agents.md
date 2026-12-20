# Coding agents

Claude Code and Codex run build and test commands through a shell. Because sendaway is a PATH shim, an agent that types `make test` gets a remote run without any change to its tools or prompts. This page covers what has to be true for the shims to take effect and how the agent should read the result.

## Shims must be first on PATH in the agent's shell

The agent only reaches sendaway when `make`, `go` and the other shimmed names resolve to the shim directory in the shell the agent uses. That shell is not always the one a person types into:

- An agent that starts non-interactive shells may skip `~/.zshrc`. Put the `export PATH=...` line printed by `sendaway install-shims` in a file that shell does read, after any `mise activate` or other tool that prepends to PATH.
- Check from inside the agent's session rather than from a separate terminal: `command -v make` must print a path in `${XDG_DATA_HOME:-~/.local/share}/sendaway/bin`, and `sendaway which make test` should report `decision: remote`.
- `sendaway doctor` reports for each shim whether it comes first on PATH in the shell that runs doctor. Run it from the agent's shell as well.

A command given with an absolute path (`/usr/bin/make`) bypasses the shim, because the shim is selected by name on PATH.

## Instructions for the agent

Add this to `AGENTS.md` or `CLAUDE.md` in the project:

```markdown
Builds and tests here run on a remote host through sendaway shims. Use the usual commands (`make test`, `ctest`).
stderr ends with `[sendaway] <host> exit N · <time> · run <id> · log <path>`; N is the command's exit code.
Exit 125 with no trailer means sendaway failed, not the command; the preceding `[sendaway]` line says why.
`sendaway last` summarizes the latest run, and the full output is in its log path.
If the trailer warns that the remote run modified files, add the target to `local:` or list the files in `pull:`.
Tests that need secret files run with `sendaway local <cmd>`.
```

## Reading the result

![Anatomy of the stderr lines sendaway adds to a run: the start line with host, OS-architecture and sync time, the withheld-files line, the command's unprefixed output, the modified-files warning, and the trailer with host, exit code, duration, run id and log path as the last line.](../images/trailer.svg)

- The start line ends with the run id (`build01 linux-amd64 · sync 0.42s · run r-20250101-120000-ab12`), so a session knows its id while the command is still running and can find it in `sendaway ps`.
- The trailer is the last line of stderr. `exit N` is the command's own exit code, the same value the agent's shell sees. `killed by signal N` means the command died from a signal.
- Exit 125 with no trailer is sendaway's own failure; the last `[sendaway]` line says why, for example `connection lost during run — result unknown`. A command that itself exits 125 still gets a trailer reading `exit 125`.
- `sendaway last` prints the command, host, times, result, any modified files and the path of `output.log`. The log holds the full output of the run.
- A warning `remote run modified N synced files (not copied back)` means the command rewrote tracked files on the host and the local tree did not receive them. A formatter or code generator belongs in `local:`, or its outputs in `pull:`.
- `sendaway fetch <path>` brings a root-relative file from the host's copy, as it is now, into the `fetched/` directory of the project's newest run in the selected slot (`SENDAWAY_SLOT`), without touching the local tree. `--run <id>` names the run instead.

## Output filters

The `[sendaway]` lines go to stderr. A tool that rewrites or compresses command output and reorders the two streams moves the trailer ahead of the command's output. Add the shim names to the filter's exclude list so those commands run unfiltered. For RTK this is `exclude_commands` in its configuration:

```toml
[hooks]
exclude_commands = ["make", "cmake", "ctest", "go", "cargo", "yarn", "npm", "pnpm", "bun"]
```

When stdout and stderr go to the same file, sendaway keeps the command's output and its own lines in arrival order (see [How it works](how-it-works.md#6-output)). A filter that separates the streams removes that guarantee.

## Background tasks and the lock

Only one run per copy of a project executes at a time (the main copy and each [slot](configuration.md#slots) are separate copies). A second command in the same copy waits and prints

```
[sendaway] waiting for lock (held by: make test, 12s, run r-20250101-120000-ab12)
```

until the first finishes. An agent that starts a long build in the background and then runs another command in the same copy of the project sees that wait. The wait is not a hang; use `sendaway runs` to see what is recorded, and stop the first command to release the lock. The lock is released when the holding process ends for any reason.

Stopping an agent command with Ctrl-C or a signal sends a cancel to the host, which stops the command's process group (SIGINT, then SIGKILL after a 5 s grace period). A shell that is killed outright without signalling the shim leaves the host to notice the lost connection, which it does after 30 s without a ping.

## Several sessions on one tree and one host

Sessions that share a working tree see each other's uncommitted edits in every run. To prove what was committed, a session runs the commit and names the few files it changed on top of it:

```sh
sendaway run --commit HEAD --overlay src/parser.c -- make test
```

The host then receives `HEAD`'s tree plus `src/parser.c` from the working tree, and nothing else the other sessions have edited. A commit run does not fall back to a local run when the host is unreachable, since a local run would test the working tree. The shims do not take `--commit`; a commit run is always an explicit `sendaway run`. See [Command reference](cli.md#running-a-commit).

`sendaway ps` shows what each host is running and how loaded it is, across every session and project:

```
build01: 32 CPUs, load 18.20
RUN                     ELAPSED  COMMAND     COPY                                   STATUS
r-20261220-101500-ab12  12m4s    make test*  /Users/alice/Projects/formulon.slot-2  stage 4/12: ctest
```

The `RUN` column matches the id in a session's start line. To publish progress, a long script writes one line to the file named by `SENDAWAY_STATUS`:

```sh
if [ -n "${SENDAWAY_STATUS:-}" ]; then printf '%s\n' "stage 3/12: unit tests" > "$SENDAWAY_STATUS" 2>/dev/null || :; fi
```

The guard makes the line harmless in a local run, and a failed write never fails the build. The last line written is the one `ps` shows, and it disappears when the run ends. Use `sendaway ps` to pick a [slot](configuration.md#slots) or a host with room before starting another long run.

## Commands that stay local

Rules decide by command line, so an agent can run these without special handling:

- `local:` rules, which win over `remote:`, keep formatters, linters and dependency installs on the workstation.
- `sendaway local <command>` forces a local run, for tests that need secret files or ignored files.
- `sendaway run <command>` forces a remote run regardless of the rules, and `sendaway run --commit <rev> <command>` does so for a commit.

# Command reference

```
sendaway <command> [arguments]
```

The binary acts as `sendaway` only under that name. Under any other name (the shim links) it acts as a shim for that command and ignores the table below.

| Command | Purpose |
|---|---|
| [`init`](#init) | Write a `.sendaway.yml` for the current directory |
| [`install-shims`](#install-shims) | Link PATH shims and print the PATH line |
| [`doctor`](#doctor) | Check shims, rsync, the control directory and each host |
| [`which`](#which) | Show where a command would run |
| [`run`](#run) | Run a command on the host, ignoring the rules; with `--commit`, run a commit |
| [`local`](#local) | Run a command locally, ignoring the rules |
| [`fetch`](#fetch) | Copy paths from the host into a run of this copy |
| [`runs`](#runs) | List recorded runs |
| [`ps`](#ps) | Show the runs and load on each configured host |
| [`last`](#last) | Summarize the latest run of this project, or a given run |
| [`shell`](#shell) | Open a login shell in the project directory on the host |
| [`forget`](#forget) | Remove the project's copy and state from the host |
| [`version`](#version) | Print the version and protocol |
| [`help`](#help) | Print the command list |

Exit codes in general: 0 on success, 125 when sendaway fails. `run` ends with the command's own exit code or signal. A failure prints `[sendaway] <reason>` on stderr. A wrong number of arguments prints `[sendaway] usage error: <detail>`. Details are in [Output and exit codes](output-and-exit-codes.md).

Commands that talk to the host (`run`, `fetch`, `shell`, `forget`) need a `.sendaway.yml` above the current directory and a host from the [user configuration](configuration.md#user-configuration). They fail with `.sendaway.yml not found above the current directory` or `no host configured (set host: or a matching route in <path>)`. `ps` asks every host of the user configuration and needs no project.

## init

```
sendaway init
```

Writes `.sendaway.yml` in the current directory from the marker files found there, and prints `wrote <path> (N remote, N local, N prepare rules)`. Unused keys are written as commented empty lists. Fails with `<path> already exists` if the file exists; it never overwrites.

| Marker files | Rules written |
|---|---|
| `Makefile` | remote `[make]`; local `[make, format]`, `[make, fmt]`, `[make, format-check]`, `[make, lint]` |
| `CMakeLists.txt` | remote `[cmake]`, `[ctest]` |
| `go.mod` | remote `[go, test]`, `[go, build]`, `[go, vet]` |
| `package.json` and `yarn.lock` | remote `[yarn, test]`, `[yarn, build]`; local `install`, `add`, `remove`, `dev`, `lint`, `format`; prepare `yarn install --immutable` on `yarn.lock`, `package.json` |
| `package.json` and `pnpm-lock.yaml` | remote `[pnpm, test]`, `[pnpm, build]`; local `install`, `add`, `remove`, `dev`; prepare `pnpm install --frozen-lockfile` on `pnpm-lock.yaml`, `package.json` |
| `package.json` and `bun.lock` | remote `[bun, test]`, `[bun, run, build]`; local `install`, `add`, `remove`, `[bun, run, dev]`; prepare `bun install --frozen-lockfile` |
| `Cargo.toml` | remote `[cargo, test]`, `[cargo, build]`; local `[cargo, fmt]`, `[cargo, add]` |
| `mise.toml` | prepare `mise trust --yes` and `mise install` on `mise.toml` |

Exit 0, or 125 on failure or when arguments are given.

## install-shims

```
sendaway install-shims [names...]
```

Links each name to the running binary in `${XDG_DATA_HOME:-~/.local/share}/sendaway/bin`, replacing existing links, and prints the number linked and the PATH line:

```
linked 9 shims in /Users/you/.local/share/sendaway/bin

Add this line at the end of ~/.zshrc, after any 'mise activate':

export PATH="/Users/you/.local/share/sendaway/bin:$PATH"
```

Without names it links `make cmake ctest go cargo yarn npm pnpm bun`. A name that is empty, `sendaway` or contains `/` is rejected (`invalid shim name`), and an existing file in the directory that is not a symlink is not replaced. Exit 0, or 125 on failure.

## doctor

```
sendaway doctor
```

Prints findings in sections, each line starting with `ok`, `warn` or `FAIL`:

- `shims (<dir>)`: for each installed shim, whether it comes first on PATH. Messages: `<name>: the shim comes first on PATH`, `<name>: <path> comes before the shim; put <dir> first in PATH`, `<name>: not found on PATH; add <dir> to PATH`. With no shims: `no shims installed; run 'sendaway install-shims'`.
- `local tools`: the local rsync (`rsync <version> (protocol <n>)`, failing when the protocol is below 31) and the `cm` control directory (`<dir> is private (0700)`, `<dir> does not exist yet`, or a failure if the mode is not 0700).
- `host <name>` for each distinct host in the user configuration: the checks listed in [Build host](build-host.md#what-doctor-checks-on-the-host). With no host configured: `no host configured in <path>`.
- `project disk on <host>`, only inside a project that has a host: the free space on the host where the selected copy lives or would be created (`<host>: <size> free at <path> (min_free <size>)`, a `warn` below `min_free`, or `cannot read free space`). The copy is the one chosen by `SENDAWAY_SLOT`; an invalid value is a `FAIL` line here.

Each ssh probe times out after 30 s. Exit 0 when no line is `FAIL`, 125 when any is; `warn` lines do not change the exit code.

## which

```
sendaway which <command> [arguments...]
```

Explains where the command line would run from the current directory, without running anything:

```
command:  make test
decision: remote (matches remote rule [make])
config:   /Users/you/Projects/app/.sendaway.yml
host:     build01
env forwarded: CI, MAKEFLAGS
env dropped:   MYAPP_TOKEN (secret-like name)
(commands started by a local run stay local)
```

`decision` is one of `local (matches local rule [..])`, `remote (matches remote rule [..])`, `local (no rule matches)`, `local (SENDAWAY_PASSTHROUGH is set)` or `local (.sendaway.yml not found above the current directory)`. In the last two cases only the `command:` and `decision:` lines are printed (plus the closing line). `host:` reads `(none configured)` when no host resolves. An empty list prints `(none)`. Exit 0, or 125 on a configuration error or without a command.

## run

```
sendaway run [--commit <rev> [--overlay <path>]...] [--] <command> [arguments...]
```

Runs the command on the host regardless of the rules, with the full sequence in [How it works](how-it-works.md). Needs a project. The exit code is the command's, `125` for a sendaway failure, and sendaway dies by the signal when the command did. If the host is unreachable it falls back to a local run like a shim does, except for a `--commit` run.

Options are read only before the command, in any order. `--` ends them, and so does the first argument that does not start with `-`. An option's value is the next argument as it is, even when it starts with `-`. Any other argument starting with `-` before the command is a usage error, so a misspelled `--comit` is not sent as a command:

| Line | Cause |
|---|---|
| `usage error: --commit needs a revision` | `--commit` is the last argument. |
| `usage error: --commit given twice` | |
| `usage error: --overlay needs a path` | `--overlay` is the last argument. |
| `usage error: --overlay needs --commit` | `--overlay` without `--commit`. |
| `usage error: overlay "<path>" is not a clean root-relative path` | An overlay that is empty, absolute, `.`, or not in its cleaned form (`./a`, `a/`, `a/../b`). |
| `usage error: unknown run option "<arg>"` | Any other argument starting with `-` before the command. `--commit=<rev>` and `--overlay=<path>` add `(write --commit <rev> / --overlay <path> as two arguments)`. |
| `usage error: run needs a command` | No command, or only `--`. |

### Running a commit

`--commit <rev>` runs the commit `<rev>` instead of the working tree. `<rev>` is anything git resolves to a commit (a branch, a tag, `HEAD~1`, a short sha). It is resolved to the full sha before the run waits for any lock, so a branch that moves in the meantime does not change what runs. A value that is not a commit fails with `--commit <rev>: not a commit`.

The files the host receives are the commit's tree, minus the secret set and `exclude:` paths, plus the overlays. Uncommitted changes, new untracked files and files deleted locally in the working tree are not sent. Each `--overlay <path>` takes the working-tree state of a root-relative file or directory: changed and new files are sent, and files deleted locally are removed from what is sent. A directory covers everything below it. An overlay that names no file in the working tree or in the commit fails with `overlay "<path>" matches no file in the working tree or the commit`, and a secret-like file inside an overlay is withheld as in any run.

The host's copy is a real repository: `git rev-parse HEAD` there prints the full sha and `git ls-files` lists the commit's paths. The copy is the same one a normal run of that project and slot uses, so build outputs carry over between the two kinds of run. A file that is the same in the working tree and the commit is not sent again and keeps its modification time, and a path that disappears and returns when you switch kinds is treated as replaced (see [How it works](how-it-works.md#4-session)).

Three more differences from a normal run:

- The start line is followed by `commit <12-digit sha>`, or `commit <12-digit sha> with overlays: <files>` when overlays were given. At most five files are named, then `, and <n> more`.
- A host that cannot be reached ends the run with `<host> unreachable (<reason>); a --commit run does not fall back to a local run` and exit 125, because a local run would test the working tree instead. Files vanishing from the export during the sync fail the run with `sync failed: files vanished from the export`.
- Files collected by `pull:` after a successful run are stored in the run record's `fetched/` directory, not in the project tree, and the run prints `pulled files are in <dir>`. They are deleted with the record.

The `.sendaway.yml` of the working tree applies, not the one in the commit: rules, `env:`, `prepare:`, `pull:`, `artifacts:`, `exclude:`, `slots` and the host. A working directory that holds tracked or unignored files in the working tree but does not exist in the commit fails with `cwd <path> does not exist in commit <12-digit sha>`. A commit with paths that differ only in case fails when the workstation's state directory is on a case-insensitive file system. A submodule in the commit fails as in any run.

sendaway keeps the prepared tree for each copy under `${XDG_STATE_HOME:-~/.local/state}/sendaway/exports/`, so later commit runs rewrite only the paths that differ. It never writes the repository's `.git/index`. Exports unused for 14 days are removed after a run, and [`forget`](#forget) removes the export of its copy.

## local

```
sendaway local <command> [arguments...]
```

Runs the real command locally regardless of the rules, with `SENDAWAY_PASSTHROUGH=1` set so commands it starts stay local. The shim directory is skipped when looking up the command. The process is replaced by the command, so its exit code and signals are the command's. Works outside a project. Exit 125 if the command cannot be found or started.

## fetch

```
sendaway fetch [--run <id>] <path...>
```

Copies root-relative paths from the host's copy of the project (the one selected by `SENDAWAY_SLOT`, see [Slots](configuration.md#slots)) into the `fetched/` directory of a recorded run (`${XDG_STATE_HOME:-~/.local/state}/sendaway/runs/<id>/fetched/`), keeping their relative layout. The local tree is not changed.

Fetch takes the copy's current content, not its content as of the run that receives the files. That holds while another session is running a command in the copy as well. The run that receives the files is chosen like this:

- Without `--run`, the newest recorded run whose project root is this project and whose slot is the selected one.
- With `--run <id>`, that run. It must belong to this project and to the selected slot, and it must be the newest record of this copy. A run with a newer record in the same copy is refused, because the files would be filed under a record that no longer matches the copy.

`--run` is recognized only as the first argument, so `fetch <path> --run <id>` treats `--run` and the id as paths, which the checks below refuse. A value starting with `-` is taken as a run id.

The same checks as `pull:` apply: directories are copied recursively; missing paths, symlinks, native binaries and archives are refused (`pull refused: <path> (<reason>)`). Prints nothing on success. Exit 0, or 125 on failure. Fetch waits for the host's lock for that copy, so it queues behind a running command.

Failures of the run selection exit 125 with a line from [Run selection](output-and-exit-codes.md#run-selection): no recorded run for this project, slot or copy (with the slot to select when another slot of the project has runs), a `--run` value that is not a run id, unknown, still without a record, or from another project or slot, and a run that is not the newest of this copy. `fetch --run <id>` without a path fails with `usage error: fetch needs at least one path`.

## runs

```
sendaway runs
```

Lists recorded runs, newest first, one per line:

```
r-20250101-120000-ab12  build01  exit 1  42.3s  make test
```

The fields are the run id, host, result (`exit N`, `signal N`, or `failed` when sendaway failed), the duration and the command line. A commit run ends with `  (commit <12-digit sha>)`. A run whose project tree now differs from what it saw is followed by `  (tree changed since this run)`; a commit run never is. With no records it prints `no runs recorded` and exits 0.

## ps

```
sendaway ps [--all]
```

Asks every host of the [user configuration](configuration.md#user-configuration) what it is running, so it works outside a project too. The hosts are queried in parallel and printed in configuration order, separated by a blank line:

```
build01: 32 CPUs, load 18.20
RUN                     ELAPSED  COMMAND     COPY                                   STATUS
r-20261220-101500-ab12  12m4s    make test*  /Users/alice/Projects/formulon.slot-2  stage 4/12: ctest
```

The first line is the same CPU line `doctor` prints (`load unknown` when the host cannot report it). Each running command gets a row:

| Column | Content |
|---|---|
| `RUN` | The run id, as printed in the run's start line. It can appear here before the start line does. `-` for `fetch`, `forget` and eviction. |
| `ELAPSED` | The time since the run asked the host for its copy's lock, so a wait for that lock is included. |
| `COMMAND` | A label: the text of the `remote:` rule that matched, as written in `.sendaway.yml` (`make test*`), or the base name of the command's first word when no rule matched. `fetch`, `forget` or `evict` for those operations. The arguments and the environment are never recorded. |
| `COPY` | The copy's root on the host. |
| `STATUS` | The first line of the run's status file, or `-`. See below. |

`--all` adds `idle copies:` with the `LAST USED` age and the `COPY` of each copy that is not running anything, marking a copy whose directory is gone with `(missing)`. A copy whose state directory was removed is not listed. With nothing running the table is replaced by `no runs`.

All times are measured with the host's clock, so a difference between the workstation's and the host's clocks does not show. A host that cannot be reached, or that runs another protocol, is reported as `[sendaway] <host>: <reason>` on stderr; the other hosts are still printed and the exit code is 125. Without a configured host it fails with `no host configured in <path>`. Any other argument is `usage error: ps takes only --all`. The table is for reading, and its layout is not a stable format.

### Status line

The host gives each run a status file and puts its path in `SENDAWAY_STATUS`, for the prepare commands and the command alike. A script that writes one line to it shows that line in `STATUS` while the run is going:

```sh
if [ -n "${SENDAWAY_STATUS:-}" ]; then printf '%s\n' "stage 3/12: unit tests" > "$SENDAWAY_STATUS" 2>/dev/null || :; fi
```

The guard keeps the script working in a local run, where the variable is not set, and a failed write never fails the build. The last write wins, and a read that lands during a write can show an empty status. `ps` reads the first line of the first 4 KiB of the file, shows at most 80 characters and replaces control characters with spaces. The file is emptied when the run starts, before the command starts and when the run ends. A status from an earlier run is never shown.

## last

```
sendaway last [--run <id>]
```

Summarizes a recorded run:

```
run:      r-20250101-120000-ab12
command:  make test
cwd:      /Users/you/Projects/app
host:     build01
started:  2025-01-01T12:00:00+09:00
duration: 42.3s (sync 0.42s)
result:   exit 1
modified: src/gen.c, src/gen.h
log:      /Users/you/.local/state/sendaway/runs/r-20250101-120000-ab12/output.log
(tree changed since this run)
```

Inside a project (a `.sendaway.yml` above the current directory; the file is not validated) it summarizes the newest run of that project in any slot. Elsewhere it summarizes the newest run on this machine. `--run <id>` summarizes that run instead: inside a project it must belong to the project, in any slot and of any age, and elsewhere any recorded run is accepted. `--run` must be the first argument; any other argument fails with `usage error: this command takes no arguments`.

A commit run adds `commit:   <full sha>` after `command:`, and `overlays: <the --overlay values>` when there were any. `error:` appears for a run that failed inside sendaway, `modified:` when the host changed synced files, and the final line when the tree changed since the run. Exit 0, or 125 when there is no such run. The lines are `no runs recorded for this project` inside a project, `no runs recorded` elsewhere, and the `--run` lines in [Run selection](output-and-exit-codes.md#run-selection).

## shell

```
sendaway shell
```

Replaces the process with an interactive ssh session to the project's host, in the directory of the copy selected by `SENDAWAY_SLOT` (`cd <root> && exec "$SHELL" -l`), with a tty. The connection shares the options of a run, minus `BatchMode` and `-T`, so a password prompt works. Nothing is synced; the host shows the tree as the last run left it. Exit status is ssh's. Use it to inspect a failed run's directory on the host.

## forget

```
sendaway forget
```

Removes the project's directory on the host and sendaway's remote state for it (the saved manifest and prepare hashes), after taking the host's lock for it, and then the copy's local export of a commit run (see [`run`](#run)), unless a run on this workstation is using it. In that case it prints `local export in use; left in place: <path>` and still exits 0. Only the copy selected by `SENDAWAY_SLOT` is removed; the other copies stay. On success it prints `[sendaway] <host>: removed <copy root> and its state`. The next run sends the whole tree again and re-runs every `prepare:` rule. Local run records are not touched. Exit 0, or 125 on failure.

## version

```
sendaway version
```

Prints two lines to stdout:

```
sendaway <version>
protocol <n>
```

Both ends must report the same protocol. Exit 0.

## help

```
sendaway help
```

Also `-h` and `--help`. Prints the command list to stdout and exits 0. Running `sendaway` with no arguments prints the same text to stderr and exits 125. An unknown command prints `[sendaway] unknown command "<name>" (see 'sendaway help')` and exits 125.

## Internal command

`sendaway remote-exec` is the host side of a session. It is started by sendaway over ssh and speaks the framed protocol on stdin and stdout. It is not meant to be run by hand.

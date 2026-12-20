# Output and exit codes

Every line sendaway adds begins with `[sendaway] ` and goes to stderr. When stdout and stderr are the same file, the lines and the command's output appear in arrival order. Lines are also written to the run's `output.log`.

Placeholders: `<host>` is the ssh alias, `<id>` a run id such as `r-20250101-120000-ab12`, `<n>` a number.

## Lines of a normal run

In the order they appear.

| Line | When |
|---|---|
| `waiting for lock (held by: <argv>, <time>, run <id>)` | Another run in the same copy of the project (the main copy or the same [slot](configuration.md#slots)) holds the local lock. `waiting for lock (held by unknown)` when the holder record is unreadable. |
| `waiting for remote lock (held by run <id>, <label>, <time>)` | The host's lock for the copy is held, for example by another workstation or another session on this one. `<label>` is the matched `remote:` rule or the command's name. When `fetch`, `forget` or an eviction holds it, the line is `(held by <fetch\|forget\|evict>, <time>)`. `(held by run <id>, <time>)` when the holder has no label, and `(held by unknown)` when the record is unreadable. The holder named can be a run that finished a moment ago (see the [FAQ](faq.md#waiting-for-a-lock)). |
| `remote clock differs from local by <d>; make may misjudge mtimes` | Clock difference over 2 s. |
| `remote state missing; locally deleted files may linger — run 'sendaway forget' to start clean` | The host has a project directory but no record of the previous push. |
| `previous sync to this copy did not finish; build outputs may be stale — run 'sendaway forget' to start clean` | The host session that last pushed to this copy ended before it recorded the modification times it adjusted (for example the host process was killed). The copy may hold build outputs older than the sources. |
| `cannot adjust mtimes: <error>` | The host could not read, restore, raise or store the modification times of replaced files (see [How it works](how-it-works.md#4-session)). The run continues. |
| `cannot measure free space on <path>: <error>` | The host could not read the free space; the run continues without the `min_free` check. |
| `freed <size> (removed <root>, last used <age> ago)` | The host removed an idle copy (another project's, or this project's own slot) to reach `min_free`. One line per removed copy. |
| `largest sendaway copies on this filesystem:` followed by up to five lines `  <size>  <root>  (last used <age> ago[, in use][, this copy])` and `sendaway copies hold <size> of <size> used on <path>` | Printed before `remote disk low` when the host refuses for lack of space, so the lines show what fills the filesystem. Every sendaway copy on it is listed, largest first and by root for equal sizes. `in use` marks a copy whose lock is held, `this copy` the project's own copy. The last line adds up the outermost copies only and is left out when the used space cannot be read. |
| `<host> <os>-<arch> · sync <s>s · run <id>` | Start line, once the push has finished. `<os>-<arch>` is the host's, for example `linux-amd64`. In a slot the host reads `<host> slot <n>`. The run id is the one in the trailer and in the `RUN` column of `sendaway ps`. |
| `commit <sha>` or `commit <sha> with overlays: <paths>` | Directly after the start line of a `sendaway run --commit` run. `<sha>` is the first 12 digits. At most five overlay files are named, then `, and <n> more`. |
| `some files vanished during sync` | rsync reported files that disappeared during the transfer. |
| `not sent (secret-like): <path>, ...` | Files withheld by the secret rules or `exclude:`. |
| `tree is <x> MiB, over 256 MiB; largest: <path> (<x> MiB), ...` | The manifest is larger than 256 MiB; names the five largest files. |
| `symlinks pointing outside the repository are sent but dangle on the host: <path>, ...` | Symlinks that leave the root. |
| `name differs only in case from the file on disk (case-only rename?): <path>, ...` | On a case-insensitive file system, a transferred name differs in case from the file on disk. |
| prepare output | Output of a `prepare:` command, each line prefixed. |
| (command output) | Unprefixed. |
| `artifacts not collected: <path> (<reason>), ...` | After a failed run, artifacts refused (`symlink`, `elf`, `macho`, `pe`, `ar`, `limit`). `artifacts not collected: <error>` if the copy failed. |
| `remote run modified <n> synced files (not copied back): <paths> … and <k> more — add this target to local: or list the files in pull:` | The command changed, replaced or deleted synced files that were not collected. At most five paths are named; `… and <k> more` appears only past five. |
| `<host> exit <n> · <s>s · run <id> · log <path>` | Trailer. `killed by signal <n>` replaces `exit <n>` when the command died by a signal. `<path>` is the run's `output.log`. In a slot the host reads `<host> slot <n>`. |
| `pulled files are in <dir>` | After a successful `--commit` run that collected `pull:` files, which are stored in `<dir>` instead of the project tree. |
| `prune run records: <error>` | Deleting old [run records](how-it-works.md#9-run-records) failed after the run's own record was written. |
| `prune exports: <error>` | Deleting old local exports of commit runs failed. The run's own result is not affected. |

The trailer is the last line of a completed run. It is also printed after an interrupt, with `killed by signal <n>` for the signal that interrupted the shim.

## Fallback

| Line | Meaning |
|---|---|
| `<host> unreachable (<reason>), running locally` | The network path to the host failed before it answered, and the command runs locally at lowered priority. `<reason>` is one of `Could not resolve hostname`, `Connection timed out`, `Operation timed out`, `No route to host`, `Connection refused`, `Network is unreachable`. |

A `sendaway run --commit` run never falls back; see the failure lines below.

## Failure lines (exit 125)

A failing run prints one of these as its last line and exits with 125. No trailer is printed. The `pull` lines come after the command has succeeded, so they end with `— the command exited 0 · run <id> · log <path>`.

| Line | Cause |
|---|---|
| `usage error: <detail>` | Wrong arguments to `run` (for example `--commit needs a revision`, `--overlay needs --commit`, `unknown run option "<arg>"`) or to `ps`. The cases of `run` are in the [command reference](cli.md#run). |
| `--commit <rev>: not a commit` | `<rev>` is not a commit, or is empty. |
| `overlay "<path>" matches no file in the working tree or the commit` | An overlay that selects nothing. Other overlay failures read `overlay "<path>" is not a clean root-relative path`, `overlay "<path>": <git error>` and `overlay "<a>" needs "<b>", which is a file in the commit; overlay "<b>" as well`. |
| `cwd <path> does not exist in commit <sha>` | A `--commit` run from a directory that holds tracked or unignored files but is not in the commit. |
| `commit <sha> has paths that differ only in case ("<a>", "<b>"), and <dir> is case-insensitive` | A `--commit` run whose local export would lose a file on a case-insensitive file system. |
| `export: <error>` | The local export of the commit could not be prepared, for example a missing LFS object. |
| `<host> unreachable (<reason>); a --commit run does not fall back to a local run` | The host could not be reached before it answered. |
| `sync failed: files vanished from the export` | A file of a `--commit` run's export disappeared during the sync. |
| `<file>:<line>: <message>` | Invalid `.sendaway.yml` or user configuration, for example `slots must be a whole number from 0 to 8`. |
| `SENDAWAY_SLOT=<n> is not enabled: slots is <N> in .sendaway.yml` | `SENDAWAY_SLOT` names a slot the project does not enable. |
| `SENDAWAY_SLOT="<value>" is not a slot number` | `SENDAWAY_SLOT` is not a non-negative whole number. |
| `no host configured (set host: or a matching route in <path>)` | No default host and no matching route. |
| `git rev-parse: <git stderr>` | git could not report the top level of the project, for example outside a repository. |
| `.sendaway.yml must sit at the git top level` | The configuration is in a subdirectory of the repository. |
| `git worktrees are not supported` | `.git` is not a directory. |
| `git submodule "<path>" is not supported` | The tree contains a submodule. |
| `nested git repository "<path>" is not supported` | A directory containing its own repository. |
| `path "<path>" is not stored in NFC on disk; rename to NFC` | A non-ASCII name stored in another Unicode form. |
| `argv[0] "<name>" contains '='` | The command word looks like an assignment. |
| `local lock: <error>` | The local lock could not be taken. |
| `protocol mismatch: local sendaway <v> speaks protocol <n>, remote sendaway <v> speaks protocol <n>; install the same version on both sides` | Different protocols on the two ends. |
| `connection lost during sync — nothing ran` | The connection dropped before the push finished. The command never started. |
| `connection lost during run — result unknown` | The connection dropped after the push. The command may have run. |
| `sync failed: <error>` | rsync failed. |
| `remote clock differs from local by <d> (limit <d>); sync the clocks` | Clock difference over 60 s. |
| `remote lock: <error>` | The host's lock could not be taken. |
| `remote disk low: <free> free on <path>, min_free is <min>; removed <n> other copies — clean build outputs in this project or lower min_free` | Evicting idle copies did not free `min_free`. The `; removed <n> other copies` part appears only when copies were removed. |
| `prepare <command> exited <n>` | A `prepare:` command failed. |
| `pull refused: <path> (<reason>), ...` | `pull:` paths that are missing (`missing`), symlinks (`symlink`), native binaries (`elf`, `macho`, `pe`, `ar`) or archives (`archive`). Nothing is copied. |
| `pull destination <path> is a symlink; refusing to write through it` | A local destination contains a symlink. |
| `pull failed: <error>` | The copy back failed. |
| `protocol error from remote-exec: <error>` | The host sent an unexpected frame. |
| `remote-exec exited <n> without a result` | The host process ended with no exit frame. |
| `remote-exec ended before the push` | The host session ended before it was ready. |
| `cancelled` | The host stopped the session (a cancel, a closed connection, or 30 s without a ping). |
| `record run: <error>` | The run's `meta.json` could not be written. |
| ssh's own message | The connection failed before hello for a reason that is not a fallback case, for example `Permission denied (publickey).` or `Host key verification failed.`. ssh's stderr is shown as is. When it is empty, the line is `remote-exec exited <n> without a result`. |

`sendaway ps` prints `[sendaway] <host>: <reason>` for each host it could not query, using the same wording as a run (`protocol mismatch: ...`, ssh's message), and exits with 125 after printing the other hosts. With no host in the user configuration it fails with `no host configured in <path>`.

Commands other than a run print the same `[sendaway] <message>` form on failure, for example `[sendaway] fetch failed: <error>`, `[sendaway] no runs recorded` (`last` outside a project) and `[sendaway] unknown command "<name>" (see 'sendaway help')`.

## Run selection

`fetch` and `last` print one of these and exit with 125 when they cannot pick a run. `fetch` uses the project's root and the slot selected by `SENDAWAY_SLOT`; `last` uses the root only.

| Line | Cause |
|---|---|
| `usage error: --run needs a run id` | `--run` is the last argument. |
| `invalid run id "<id>"` | The value is not of the form `r-<yyyymmdd>-<hhmmss>-<4 hex digits>`, including an empty value. A value starting with `-` is read as an id. |
| `run "<id>" not found` | No run directory has that id. |
| `run "<id>" has no record yet (still running or abandoned)` | The run has no `meta.json`: it is still running, or its shim died. |
| `run "<id>" belongs to "<root>", not this project` | The run was recorded for another project. |
| `run "<id>" ran in slot <n>, not slot <m>` | `fetch --run` names a run of another slot of this project; `<n>` is the run's slot and `<m>` the selected one. |
| `run "<id>" is not the latest run of this copy; the host copy has changed since` | `fetch --run` names a run that has a newer record in the same root and slot. |
| `no runs recorded for this project` | No recorded run has this project's root (`fetch`, `last`). |
| `no runs recorded for slot <n> of this project` | `fetch` with slot `<n>` (not 0) selected, and no recorded run has this project's root. |
| `no runs recorded for <the main copy\|slot <n>> of this project (latest run is in slot <m>; set SENDAWAY_SLOT=<m>)` | `fetch`: the project has runs, but none in the selected copy. For slot 0 the hint reads `unset SENDAWAY_SLOT`. |

## Exit codes

![Where a run can end: config errors, auth and host key failures, sync and prepare failures, dropped connections and refused pulls exit 125, an unreachable host runs the command locally, and otherwise the command's own exit code or signal comes back unchanged.](../images/outcomes.svg)

| Code | Meaning |
|---|---|
| `0`-`255` | The command's own exit code, unchanged. |
| killed by a signal | sendaway dies by the same signal. If the signal is ignored in the shim's process, it exits with 128 plus the signal number. |
| `125` | sendaway failed, or the run could not be completed or collected. The last `[sendaway]` line gives the reason. |

Details:

- A command that exits normally gives that code, including 125 itself if the command chooses it. Check for the trailer to tell a command's 125 from sendaway's.
- A command killed by a signal on the host is reported as `killed by signal <n>`, and the shim dies by that signal. Its exit status is then 128 plus the signal number as the shell sees it.
- An interrupt of the shim (Ctrl-C, SIGTERM, SIGHUP) stops the remote process group, prints the trailer with `killed by signal <n>`, and ends the shim by that signal.
- A failure while collecting `pull:` paths (`pull refused`, `pull destination`, `pull failed`) exits with 125 even when the command itself exited 0.
- `sendaway doctor` exits with 125 when any check is `FAIL`. `warn` lines do not count.
- A run that falls back to a local execution has the exit code of the local command.

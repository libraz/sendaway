# How it works

This page follows one remote run from the shim's decision to the recorded result.

## 1. Decision

![A shim checks, in order, SENDAWAY_PASSTHROUGH, the upward search for .sendaway.yml, a local: match and a remote: match, and only a remote: match that no local: rule overrides leaves the machine, while the rule [make, test] matches make test, make -j4 test and make -C sub test but not make tests.](../images/routing-decision.svg)

The shim finds `.sendaway.yml`, matches the command line against the rules (see [Configuration](configuration.md#remote-and-local-rule-syntax)) and takes one of three paths:

- No `.sendaway.yml`, or `SENDAWAY_PASSTHROUGH` set to a non-empty value: the real binary replaces the shim process, untouched.
- A `local:` match, or no match: the real binary is started with `SENDAWAY_PASSTHROUGH=1` added to its environment. Commands that process starts therefore stay local too.
- A `remote:` match: the remote run below.

The real binary is found by searching PATH while skipping the shim directory. `sendaway run <command>` forces the remote path and `sendaway local <command>` the local one, both ignoring the rules. `sendaway run --commit <rev> <command>` forces the remote path for a commit instead of the working tree (see [Command reference](cli.md#running-a-commit)).

## 2. Preconditions

Before anything is sent, the shim checks the project root: `.sendaway.yml` must sit at the git top level, and `.git` must be a directory (git worktrees are refused). It then creates the run record directory, so even a failed run can be inspected.

The shim takes a local lock per copy of the project on the host (keyed by the copy's root path, so each [slot](configuration.md#slots) has its own). While another run in the same copy holds it, the shim prints `waiting for lock (held by: <argv>, <time>, run <id>)` and waits. The lock is released when the holding process ends, however it ends.

## 3. File sets

![Git splits the working tree into a manifest, a secret set carved out of it and an ignored set; one rsync sends the manifest minus the secret set to the same absolute path (a slot copy uses `<root>.slot-<n>`) and a parallel rsync syncs .git, while the host deletes what the previous run sent and this one does not, leaves ignored paths alone, and a submodule, nested repository or non-NFC name ends the run with exit 125 before anything is sent.](../images/file-sets.svg)

The shim builds three sets with git, so negation patterns, `.git/info/exclude` and `core.excludesFile` behave as they do for git:

- **Manifest**: files in the work tree that git tracks or does not ignore, sorted. A tracked file that was deleted locally is not in it.
- **Ignored set**: untracked paths git ignores. They are never sent, and the host's copies of them are left alone, so build directories survive between runs.
- **Secret set**: manifest files withheld by the secret rules or by `exclude:` (see [Security](security.md#secret-files)). They are removed from the manifest and listed in `not sent (secret-like)`.

A commit run (`sendaway run --commit <rev>`) builds the sets from a different source. A persistent export of the commit's tree, kept per copy in sendaway's local state directory, is updated to that commit's content, and each `--overlay` path is copied over it from the working tree (a path deleted in the working tree is removed). The manifest is the export's file list, and the secret set is judged on the same rules. Uncommitted changes outside the overlays never enter the export, and sendaway never writes the repository's own `.git/index` to make it.

The manifest fails the run on a git submodule, a nested repository, or a file name that is not stored in NFC on disk. Symlinks that point outside the repository are sent but dangle on the host, and a warning names them. A manifest larger than 256 MiB produces a warning naming the five largest files.

## 4. Session

![One remote run: the shim and the build host exchange hello, request, ready, pushed and output frames over one ssh connection; a connection lost before pushed means nothing ran, after it the result is unknown.](../images/session-sequence.svg)

The run uses one ssh connection, started as `sendaway remote-exec` on the host and kept in the background for ten minutes by ssh's control master so later runs reconnect quickly. The control socket is named after the alias and the configuration `ssh -G` resolves for it, so editing the `Host` entry makes the next run open a new connection; the old one exits once idle. The session proceeds in this order:

1. **hello.** The host sends its protocol, version, OS and architecture. If the protocol differs, the run stops with the message `protocol mismatch: local sendaway <version> speaks protocol <n>, remote sendaway <version> speaks protocol <n>; install the same version on both sides`.
2. **request.** The shim sends one JSON line: the run id, a label, root, working directory, command, forwarded environment, manifest, prepare rules, `pull:` and `artifacts:` paths, whether output is merged, the send time, and the `min_free` floor. The label is the text of the `remote:` rule that matched or, failing that, the base name of the command's first word; the arguments are not part of it.
3. **Remote lock.** The host takes a lock for the copy's root. The lock's holder record holds the run id, the label, the start time and the pid. While it is held by another session the host reports `waiting for remote lock (held by run <id>, <label>, <time>)`, and `sendaway ps` shows the same record. The host also compares clocks here: a difference over 2 s is noted, over 60 s ends the run with `remote clock differs from local by <d> (limit <d>); sync the clocks`.
4. **Deletions.** The host deletes files from its copy that the previous run sent and this one does not, then removes parent directories that became empty. A path whose type changed (a file where a directory is needed, a directory where a file or symlink is needed) is cleared so the push can replace it. A directory that exists only on the host is never removed. Without remote state, the host notes `remote state missing; locally deleted files may linger — run 'sendaway forget' to start clean`.
5. **ready.** The host reports it is ready for the push. Before that it restores modification times, see Push.
6. **Push.** Two rsyncs run in parallel: one for the working tree, one for `.git`. The tree rsync is anchored at the root and excludes the ignored set, the secret set and `exclude:` entries. The `.git` rsync deletes stale files there but leaves `config`, `FETCH_HEAD`, `hooks/`, `logs/`, `*.lock` and `objects/tmp_*` alone. In a commit run it also leaves `HEAD` and `index` alone, and a third rsync sends the export's `HEAD` (the commit's sha) and `index` in their place, so the host's copy is a repository at that commit. An rsync exit of 24 (files vanished) is tolerated and reported as `some files vanished during sync`.

   The sources a push replaces would otherwise keep the older local modification time and could look older than the build outputs from an earlier run, so make would not rebuild them. After the push the host raises the modification time of each regular file whose content it replaced to the time the push ended, when the local time is older, and records the change in the copy's state (`mtimes.json`). A regular file that is new on the host is treated the same way whenever the host holds a record of an earlier push to the copy. A path that left the copy and returned, for example when runs alternate between the working tree and a commit, is therefore newer than the stale outputs built from it. The adjustment also runs when the push fails or is cancelled before `pushed`. Before the next push the host puts the recorded files that are still as it left them back to their local modification time, so rsync's size and time check skips them, and raises them again afterwards. A file the host's command rewrote, or that changed locally, is dropped from the record. On the first push to a copy, when there is no such record, files keep the modification time they arrived with. If the host session ends before the adjustment is stored, the next run notes `previous sync to this copy did not finish; build outputs may be stale — run 'sendaway forget' to start clean`. A failure in this step prints `cannot adjust mtimes: <error>` and the run continues.
7. **pushed.** The shim tells the host the push is complete and prints the start line and any warnings. The start line carries the run id, so a session can match its run to a row of `sendaway ps` while the command is still running. The host saves the manifest as its record of what was sent, and writes a minimal `.git/config` with no remotes.
8. **Prepare.** Rules whose inputs changed run (see [Configuration](configuration.md#prepare)).
9. **Command.** The host starts the command and relays its output.

A session cancelled before `pushed` leaves the host's saved manifest as it was.

**Free space.** Under the lock, the host records the copy's root in its state and takes the time as the project's last use. Before the deletions it measures the free space of the filesystem holding the root (of the nearest existing parent when the root is not there yet). Below `min_free` it removes the copies of other projects and the project's own idle slots, least recently used first, and notes each as `freed <size> (removed <root>, last used <age> ago)`, stopping as soon as enough is free. A copy is only a candidate when its recorded root is a clean absolute path that hashes to its own state directory (so an edited record cannot redirect a deletion), lies on the same filesystem, is neither above, below nor equal to this copy's root, does not contain sendaway's own state directory, and its lock is free. If the space is still short, the host first notes which copies fill the filesystem, then the run fails with `remote disk low: <free> free on <path>, min_free is <min>; removed <n> other copies — clean build outputs in this project or lower min_free`. The note lists up to five sendaway copies on that filesystem, largest first, each as `<size>  <root>  (last used <age> ago[, in use][, this copy])`, followed by `sendaway copies hold <size> of <size> used on <path>`, which adds up the outermost copies only. A copy counts as `in use` when its lock is held; checking that takes the lock for an instant. A `min_free` of `0` skips the check.

## 5. How the command is launched

The host starts the command in its own process group, with stdin on `/dev/null`, in the working directory the shim used (created if missing). It is launched through the user's login shell:

```
$SHELL -lc 'exec env -- "$@"' sendaway NAME=value ... command args...
```

The login shell reads the host profile, which sets PATH for the toolchain. The `env` call then applies the forwarded variables on top of whatever the profile set, so a forwarded `MAKEFLAGS` or `GOFLAGS` wins.

The environment the shell starts with is built from scratch: `HOME`, `USER`, `LOGNAME`, `SHELL` and `PATH` as they are in the ssh session on the host, the forwarded variables, `SENDAWAY_PASSTHROUGH=1`, and `SENDAWAY_STATUS`, the path of the run's status file (see [Command reference](cli.md#status-line)). Nothing else crosses over, including locale variables that ssh might have forwarded. See [Security](security.md#environment-variables) for the allowlist.

## 6. Output

The host sends command output as framed chunks: `out` for stdout, `err` for stderr, `note` for sendaway's own messages from the host. The shim writes `out` to its stdout, `err` to its stderr, and notes as `[sendaway]` lines on stderr.

- **Merged.** When the shim's stdout and stderr are the same file (the same terminal, or `2>&1` into one file), the host puts the command's stdout and stderr on a single pipe, so their relative order is exactly as produced.
- **Split.** When they are different files, the host keeps two pipes. Each stream stays in order, but no ordering between the two is guaranteed.

Everything shown is also appended to the run's `output.log`, including sendaway's own lines. Anything between the shim and the terminal that reorders stderr (see [Coding agents](coding-agents.md#output-filters)) moves the `[sendaway]` lines relative to the output.

## 7. Interruption and liveness

![On the first SIGINT, SIGTERM or SIGHUP the shim sends a cancel and waits up to 10 s; the host signals the command's process group (SIGINT for a cancel, SIGTERM for a lost connection or 30 s of silence), sends SIGKILL after 5 s, and releases the lock.](../images/interruption.svg)

The shim handles SIGINT, SIGTERM and SIGHUP. On the first one it sends a cancel frame, closes the session, waits up to 10 s for it to end, prints the trailer as `killed by signal <n>`, records the run, and then dies by the same signal.

On the host, a cancel frame sends SIGINT to the command's process group. Any other cause for stopping (the connection closing, a broken output pipe, or silence) sends SIGTERM. If the group is still running after a 5 s grace period it receives SIGKILL. The host then releases the lock.

The shim sends a ping every 5 s. The host stops the session when it hears nothing for 30 s, at any stage after the request: while waiting for the lock, during the push, in prepare or in the command. A dropped network therefore stops the remote work after at most 30 s of silence. Processes that moved themselves into a new session with `setsid` are outside the group and are not stopped.

## 8. Completion

![After the command exits, exit 0 copies the pull: paths into the same place in the project tree, all or nothing, while a failure or signal copies the artifacts: paths only into the run record, and changed synced files that were not collected are reported but not copied back.](../images/collection.svg)

When the command exits, the host decides what to bring back:

- Exit code 0 and no signal: the `pull:` paths.
- Anything else: the `artifacts:` paths.

It also lists the synced files whose size or modification time changed, or that no longer exist, other than the ones collected. The shim copies the collected files, then prints:

1. The modified-file warning when that list is not empty: `remote run modified N synced files (not copied back): <up to five paths> … and K more — add this target to local: or list the files in pull:`. A command that rewrites tracked files (a formatter, a code generator) belongs in `local:`, or its outputs in `pull:`.
2. The trailer: `[sendaway] <host> exit N · <seconds>s · run <id> · log <path>`, with `killed by signal N` in place of `exit N` when the command died by a signal.

A failure while collecting, such as a refused path in `pull:`, prints the reason followed by `— the command exited 0 · run <id> · log <path>`, records the run as failed and exits with 125.

The shim then ends the way the command did: with its exit code, or by dying with the same signal. If the signal is ignored in the shim's process, it exits with 128 plus the signal number instead.

## 9. Run records

Each run has a directory `${XDG_STATE_HOME:-~/.local/state}/sendaway/runs/<id>/` (mode 0700) containing:

| File | Content |
|---|---|
| `output.log` | Everything shown during the run |
| `meta.json` | Written when the run ends: command, working directory, root, host, slot (when not 0), commit and overlays (for a commit run), times, exit code, signal, modified files, tree fingerprint, error text |
| `artifacts/` | Files collected after a failure |
| `fetched/` | Files brought back by `sendaway fetch`, and the `pull:` files of a commit run |

`meta.json` never contains environment variables. Run ids look like `r-20250101-120000-ab12` and encode the UTC start time.

After each recorded run, runs beyond the newest 100 and runs older than 14 days are deleted. Only runs with a `meta.json` count toward the 100. A directory without one (a run still in progress, or one whose shim died) is deleted only once its id is older than 14 days. A failure while deleting prints `prune run records: <error>`; the run's own record is already written. `sendaway runs` lists the records, and `sendaway last` summarizes the newest run of the project (or of the machine outside a project). Both mark a run with `(tree changed since this run)` when the project's current file sizes and times differ from what the run saw. A commit run is not marked, because it did not run the working tree.

A run that fell back to local execution leaves no record. A commit run never falls back.

## 10. Fallback

Before the host answers with hello, a failure of the network path makes the command run locally instead. The shim prints `[sendaway] <host> unreachable (<reason>), running locally`, drops the run record, releases the lock and starts the real command with `SENDAWAY_PASSTHROUGH=1` and a lowered priority (nice 10).

The reason is the matched ssh message: `Could not resolve hostname`, `Connection timed out`, `Operation timed out`, `No route to host`, `Connection refused` or `Network is unreachable`.

The fallback never applies to `Permission denied`, `Host key verification failed` or `REMOTE HOST IDENTIFICATION HAS CHANGED`, even when the same ssh output also contains an unreachable message. These end the run with exit 125 and ssh's own message. Failures after hello do not fall back either, because the host may already hold part of the work: a connection that drops before the push finishes reports `connection lost during sync — nothing ran`, and one that drops later reports `connection lost during run — result unknown`. Both exit with 125.

A `--commit` run is the exception to the fallback: it would test the working tree instead of the commit, so an unreachable host ends it with `<host> unreachable (<reason>); a --commit run does not fall back to a local run` and exit 125.

## 11. Seeing what a host is running

`sendaway ps` opens a session of its own that asks the host about its copies and ends without running anything. The host lists every copy in its state directory, and for each tells whether its lock is held, using a shared, read-only probe that does not disturb the holder. For a held copy it reads the holder record (run id, label, start time) and the first line of `status/<run id>` in the state directory. Because the status path is per run, a line written by an earlier run, even by a process that outlived it, is not shown for the current one. Output and clocks are described in [Command reference](cli.md#ps).

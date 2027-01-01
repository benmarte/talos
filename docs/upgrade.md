# Upgrading from v0.29.0 to native Talos

To move a v0.29.0 shell install to native Talos, run these commands from the
new source checkout with your original flags **except `--no-overwrite`**.
[Finish active work](#refusals) first. Check the preview before running the
second command:

```bash
bash install.sh --global --dry-run
bash install.sh --global
```

If you already have the new native program, use `talos install --global`
with the same flags instead. The installer saves the files it changes so
it can [restore the shell installation](#rollback).

## What the installer finds

The installer checks `$TALOS_HOME` (default `~/.talos`) and identifies the
installation by file contents, not names alone. Only one installer at a time
can work on the same home. Its lock covers the initial check, recovery of any
interrupted transaction, installation and rollback. A concurrent global install,
rollback or dry run exits immediately with `another Talos install or rollback
is already in progress`. Wait for the first command to finish; do not remove
the journal.

| Found | Meaning | What `install --global` does |
|---|---|---|
| nothing Talos installed | a fresh home | a normal native install |
| `scripts/talos.sh` with the v0.29.0 entry-point header, and no `bin/talos` | a v0.29.0 shell install | the upgrade below |
| `bin/talos` is an ELF or Mach-O program that names `github.com/benmarte/talos` | an earlier native install | a normal update; the replaced program stays as `bin/talos.previous` |
| `.upgrade-journal` | an interrupted upgrade or rollback | [recovers the transaction](#interruptions) and stops if it was a rollback |

These states refuse with a message, and nothing is changed:

- `bin/talos` is not a native Talos program, and a v0.29.0 install is beside
  it. v0.29.0 never wrote a `bin/talos`.
- `bin/talos` is a symbolic link, or a file that belongs to another user.
- `.install-manifest` lists `scripts/talos.sh`, but that file is missing or is
  not the v0.29.0 entry point.
- A `scripts/` directory has no v0.29.0 entry point.

If `bin/talos` is some other program of your own and no shell install is
present, it is replaced as before, and kept as `talos.previous`.

## Refusals

The **first upgrade from the shell installation** refuses before its first
write if any of the following applies. On a verified native installation
with v0.29.0 files left over, only **dormant work** can [defer cleanup](#running-it-again-and-dry-runs)
instead of blocking the update.

- **A live run**: a run whose watcher still holds its lock. v0.29.0 and native
  Talos keep runs in the same `run-control/` directory, so the check covers
  both.
- **Admission activity**: a verification command holding a slot or waiting
  in the admission queue, or a pending queue item. If your runs override
  `$TALOS_HOME/admission`, point `TALOS_ADMISSION_DIR` at the same absolute
  directory when installing.
- **Dormant work**:
  - a run that never wrote its end (Stale, Interrupted, Stop failed);
  - an ended run that `talos run --resume <id>` can still go on with;
  - in every checkout of the project map, a lane worktree or lane home with
    uncommitted changes;
  - an issue or agent branch worktree whose commits are not on the base branch
    (origin's default branch, else `main` or `master`).
- **Unreadable state**: a run record, run index, admission file, project map,
  checkout or journal that cannot be read. Work that cannot be read cannot be
  shown to be finished.

On v0.29.0, list runs and inspect one with the existing shell driver.
Replace `RUN_ID` with an ID from the list:

```bash
bash "${TALOS_HOME:-$HOME/.talos}/scripts/talos.sh" run --list
bash "${TALOS_HOME:-$HOME/.talos}/scripts/talos.sh" run --status RUN_ID
```

On native Talos, use `talos run --list` and `talos run --status RUN_ID`.
Let the work finish, stop it or resolve it, then run the installer again.

A migration, including a deferred one, refuses `--no-overwrite` even in a
preview: keeping the old playbooks while removing scripts would break them.
Use `--no-statusline` to preserve existing status commands and the Pi
extension. This can leave scripts in use. Without that flag, migration
updates recognized old status commands even for harnesses not selected
for new installation.

## The transaction

1. **Journal.** `$TALOS_HOME/.upgrade-journal` is created. One line is added
   and synced as each step ends.
2. **Backup.** The installer creates a private `upgrade-…-from-v0.29.0`
   directory in `$TALOS_HOME/backups/` and prints its path:
   - the directories are mode 0700;
   - files are stored as `blobs/<sha256>`, mode 0600, so nothing in the backup
     can be run, or found as a program, skill or service;
   - `manifest.jsonl` has one line per path: its path, its kind (`file`, `dir`,
     `link` or `absent`), its mode, its SHA-256 and its link target.

   Paths are recorded before they change, including new and replaced Oracles
   files and settings the `claude` CLI rewrites during plugin registration.
   If the installer creates the Claude directory, rollback can remove it
   when empty without backing up or deleting unrelated Claude data.
3. **Stage.** The native program is copied to `bin/.talos-upgrade-staged`.
   Then the playbooks, the plugin, the Claude Code adapter and the status lines
   are written.
4. **Switch.** The staged program is renamed to `bin/talos`, before any
   service is pointed at it.
5. **Services.** The installer migrates recognized login services, timers and
   launch commands. It reports what it changed and anything left for you.
   It removes only scripts that match v0.29.0 byte for byte and can safely
   be retired. It keeps scripts that a custom command might still use,
   including a command saved in a status-line chain. If a service or its
   settings cannot be inspected, Talos keeps the scripts rather than risk
   breaking it. Once the scripts are gone, it publishes the native role
   files. A failure rolls back the transaction, including the program.
6. **Commit.** The journal is moved into the backup directory, where it stays
   as the record.

If the initial backup fails, the installer stops before making changes.
If a later step fails, Talos restores the recorded paths and [reloads services](#rollback).
The installer keeps and reports directories it created if they now contain
other files. An interruption leaves the journal for the
[next global install](#interruptions).

The upgrade leaves the following files in place:

- `talos.pipeline.json`, `.yml` and `.yaml` (Talos needs JSON; move any YAML
  settings to `talos.pipeline.json` and remove the legacy file before running);
- `run-control/`, `admission/`, `maps/`, `access/`, `logs/` and `quality/`;
- `.install-manifest`;
- Claude Code's credentials, history, projects and todos;
- `~/.ssh`, `~/.gnupg`, `~/.netrc`, `~/.git-credentials` and `~/.config/gh`.

The backup refuses a write to any of these, and to any path outside `$HOME`
and `$TALOS_HOME`. It also refuses any path reached through a symbolic link.

## Running it again, and dry runs

With the same program, settings and dependencies, a repeat install reports
`Already up to date: nothing was changed.` It does not replace an identical
Oracles package or restart the dashboard. An updated dependency can still
change files even when the Talos program is unchanged.

If Talos verifies the installed native program and finds only [dormant work](#refusals)
blocking v0.29.0 cleanup, it automatically runs a normal native update.
`Deferring` means Talos leaves services, shell scripts, status lines and
retired skills in place. It does not change run data or worktrees. `--dry-run`
reports the deferral without changing anything.

After resolving the reported work or service issues, run `talos install --global`
again. If services or scripts can now be migrated or removed, Talos runs
the whole upgrade transaction again, with its own backup
(`upgrade-…-from-native`), and says `Finishing the upgrade of ...`. The
preview also reports any service or status line you need to change by hand.

Upgrades started in the same UTC second share one numbering sequence across
both backup types: the second gets `-2` before `-from-`, the third `-3`, and so
on. Each path is restored from the oldest backup that holds it,
including scripts removed only by a later run. Use the rollback preview to
identify the backups rather than sorting their names. An update that replaces
a different native program also keeps it as `bin/talos.previous`.

`talos install --global --dry-run` prints the plan, including what the service
step would migrate, and writes nothing. `talos install --rollback --dry-run`
names the backups a rollback would restore.

## Rollback

Stop active work and review the [rollback precautions](reference.md#rehearsing-an-upgrade-and-rollback).
Run `talos install --rollback --dry-run` and check that it names the expected
upgrade backup. If a backup journal is unreadable or malformed, Talos stops
rather than guessing which backup to restore. Resolve the reported problem
and repeat the preview. Then run `talos install --rollback`. Talos saves the current
state of the affected paths in a `rollback-…-from-native` directory under `$TALOS_HOME/backups/`
before restoring the newest committed upgrade and any earlier upgrades it
finished. This restores the v0.29.0 scripts, Claude Code settings, status
lines and service files. It does not undo changes on your issue tracker.

A rollback refuses while a run is live, a verification command holds a slot
or waits in the admission queue, or the installer cannot read the run or
admission state it needs to check. If an interrupted upgrade or rollback is
still in the journal, run `talos install --global` first to resolve it.

Talos records whether a macOS launchd job was loaded before stopping it.
If the installer is interrupted between unloading and reloading that job,
recovery can load the restored plist again. Jobs that were not loaded stay
unloaded. On Linux, Talos runs `systemctl --user daemon-reload` and restarts
only restored units that are running.

Restoring files and reloading services are separate steps. The journal stays
open through the reload, so an interruption after the files are back cannot
silently skip it. If a reload fails, follow the diagnostic and correct the
service-manager problem, then [retry recovery](#interruptions). Talos retries
the reload without restoring the files a second time.

If there is no upgrade backup, `talos install --rollback` does the same as
`install.sh --rollback`: it runs `bin/talos.previous install --global` with the
same flags. `install.sh --rollback` itself keeps working through
`bin/talos.previous` as before. That goes back one native update, not to the
shell install.

## Interruptions

If the installer is killed or the machine stops, run the global installer
again with the same home and flags. If `bin/talos` is missing, use
`bash install.sh --global` from the new source checkout. The installer
reads the journal and recovers according to the last recorded step:

- **during the initial backup**: the journal is closed without restoring
  anything, so changes made since the interruption are not overwritten;
- **after the backup but before the journal records the switch**, including during service
  migration: every recorded path is restored from the backup, and the upgrade
  then runs again from the start;
- **after the journal records the switch**: the upgrade is completed;
- **during a rollback's restore**: the restore is finished;
- **after files are restored but before service reload completes**: the
  installer resumes the reload before closing the journal;
- **before a rollback started restoring files**: its journal is closed.

While a journal is present, `--dry-run` previews **only recovery**. Recovery
checks for live work and unreadable run or admission state, as for a rollback.

**After recovering a rollback, `--global` stops.** If restoration had begun,
you stay on v0.29.0. If it had not, the native installation is unchanged;
run `talos install --rollback` again to start the rollback. Only run the
global installer again if you want to install the native version.

## Upgrading a running install

When the dashboard shows "Talos vX.Y.Z available", nothing has changed on your machine: the notice only links here and to that release's notes. To upgrade, check out the release tag in your Talos checkout and run `./install.sh --global` from it (a clean checkout at the tag reports `Talos vX.Y.Z` in `talos version`). Before you do, let active work finish, or stop it with `talos run --stop`: the install replaces the program, and `talos.previous` keeps the old one for `install.sh --rollback`. Set `dashboard.release_check` to `false` in the user file to stop the daily check.

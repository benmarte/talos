# Hooks

Read when `"${TALOS_HOME:-$HOME/.talos}/bin/talos" env` prints `ref=hooks` (`hooks.pre_dispatch` is set).

**`hooks.pre_dispatch`.** Before ANY stage prompt run `"${TALOS_HOME:-$HOME/.talos}/bin/talos" hooks pre_dispatch <role> <N> <PR> <worktree> > "$PRE"` (`PRE` from `mktemp`) and pass `--preamble-file "$PRE"` to `"${TALOS_HOME:-$HOME/.talos}/bin/talos" prompt`. A failure, a timeout or empty output is a silent no-op: dispatch without the preamble.

`post_stage` events are sent by `"${TALOS_HOME:-$HOME/.talos}/bin/talos" done`; nothing to run by hand.

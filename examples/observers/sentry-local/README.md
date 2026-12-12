# Sentry Local observer (example)

A Talos observer that turns the errors your app sends to a
[Sentry Local](https://docs.sentry.io/product/sentry-basics/local/) dev server
into stage findings. It is an example, not part of Talos core: the core knows no
tool, and this directory is the only place the tool is named.

`observer.sh` only speaks HTTP to the server, so the same script works whether
the server runs natively or in Docker.

## Configure

Add an entry to the repo's `talos.pipeline.json` (see
[`docs/reference.md`](../../../docs/reference.md) for every key):

```json
{
  "observers": [
    {
      "name": "sentry-local",
      "stages": ["developer", "qa"],
      "start":   "bash examples/observers/sentry-local/observer.sh start --url http://127.0.0.1:8969",
      "collect": "bash examples/observers/sentry-local/observer.sh collect --url http://127.0.0.1:8969 --match project=myapp --match lane=issue",
      "on_findings": { "qa": "fail", "*": "attach" }
    }
  ]
}
```

### Native server

```bash
npx sentry local            # serves http://127.0.0.1:8969
```

### Docker server

One shared container, published on the same address, so only `--url` differs
(and it is already the default):

```bash
docker run --rm -p 127.0.0.1:8969:8969 getsentry/sentry-cli:4.8.0 sentry local
```

## What it does

- `start` checks that `<url>/` answers. An unreachable server is an observer
  error under `on_error`, never "no findings".
- `collect` reads `<url>/stream` for a few seconds (`curl -sN -m <s>`). A new
  SSE reader of a `sentry local` server gets the buffered envelopes again
  (checked 2026-12-10 against `sentry-cli:4.8.0`), which is what lets a later
  stage see what happened during an earlier one. It keeps `error`/`fatal`
  events and `error`-or-above logs whose tags match `--match`, and maps
  `event_id` to `id`, the level to `severity`, the exception or message to
  `title`, the top frames to `detail`, the timestamp to `first_seen` and the
  server URL to `link`.
- `stop` has nothing to close: the server is shared.

`--match key=value` is repeatable; the value `issue` stands for
`$TALOS_ISSUE_NUMBER` and `lane` for `$TALOS_LANE`, so one config tags each
lane's events distinctly.

## A note on the buffer

The server's buffer is bounded and in memory. On a very busy server an event
can be dropped between the baseline collect and the finish collect; a larger
`--max-envelopes` on the server avoids that.

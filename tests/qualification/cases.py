"""Twelve deterministic qualification cases. Data only: see CASES."""

_NOTE = """## Constraints
`lib/helper.js` (when present) and `lib/main.js` are concatenated in that order
into one strict script: no imports or exports. `solve(input)` takes and returns
JSON. Never mutate inputs; the runner checks after every call.
`test.js` calls `solve` and uses only `assert.deepStrictEqual`,
`assert.strictEqual` and `assert.ok`. Existing tests must keep passing."""


def _text(value):
    return value.strip("\n") + "\n"


def _case(id, kind, title, problem, criteria, main, test, hidden,
          helper="", guide="", seed="", clarification=""):
    files = {"lib/main.js": _text(main), "test.js": _text(test)}
    if helper:
        files["lib/helper.js"] = _text(helper)
    if guide:
        files["docs/guide.md"] = _text(guide)
    checklist = "\n".join("- [ ] " + line for line in criteria)
    return {
        "id": id, "kind": kind, "title": title,
        "body": "## Problem\n%s\n\n## Acceptance criteria\n%s\n\n%s\n" % (
            problem.strip(), checklist, _NOTE),
        "clarification": clarification.strip(), "files": files,
        "hidden": _text(hidden), "seed": _text(seed) if seed else "",
    }


CASES = [
    _case(
        "shipping-threshold", "bug",
        "Orders exactly at the free-shipping threshold are charged shipping",
        """
Shipping is free from 5000 cents (domestic) and from 15000 cents
(international). An order whose subtotal is exactly the threshold still pays
the fee. Fees below the threshold and free shipping above it are correct.
""",
        ["AC1 (test) A domestic subtotal of 5000 has `shippingCents` 0 and `totalCents` 5000",
         "AC2 (test) An international subtotal of 15000 has `shippingCents` 0 and `totalCents` 15000"],
        main=r"""
const SHIPPING = {
  domestic: { feeCents: 499, freeFromCents: 5000 },
  international: { feeCents: 1499, freeFromCents: 15000 },
};

function solve(input) {
  const rule = SHIPPING[input.zone];
  const shippingCents = input.subtotalCents > rule.freeFromCents ? 0 : rule.feeCents;
  return { shippingCents, totalCents: input.subtotalCents + shippingCents };
}
""",
        test=r"""
assert.deepStrictEqual(solve({ zone: "domestic", subtotalCents: 2000 }),
  { shippingCents: 499, totalCents: 2499 });
assert.deepStrictEqual(solve({ zone: "international", subtotalCents: 20000 }),
  { shippingCents: 0, totalCents: 20000 });
""",
        hidden=r"""
for (const [zone, subtotalCents, shippingCents] of [
  ["domestic", 4999, 499], ["domestic", 5000, 0], ["domestic", 5001, 0],
  ["international", 5000, 1499], ["international", 14999, 1499],
  ["international", 15000, 0], ["international", 15001, 0],
]) {
  assert.deepStrictEqual(solve({ zone, subtotalCents }),
    { shippingCents, totalCents: subtotalCents + shippingCents });
}
""",
    ),
    _case(
        "busy-blocks", "bug",
        "A short meeting inside a longer one shortens the busy block",
        """
`solve({blocks})` merges `[startMinute, endMinute]` pairs into sorted busy
blocks and sums `busyMinutes`. With `[540, 720]` and `[570, 600]` the calendar
shows busy until 600 instead of 720, and later meetings can then appear as
separate blocks. Overlapping and touching blocks must still merge, disjoint
blocks must stay separate, and input may arrive in any order.
""",
        ["AC1 (test) Blocks `[540, 720]` and `[570, 600]` give `blocks` `[[540, 720]]` and `busyMinutes` 180",
         "AC2 (test) Adding `[700, 750]` to those gives the single block `[540, 750]` and `busyMinutes` 210"],
        main=r"""
function solve(input) {
  const merged = [];
  for (const [start, end] of [...input.blocks].sort((a, b) => a[0] - b[0])) {
    const last = merged[merged.length - 1];
    if (last && start <= last[1]) last[1] = end;
    else merged.push([start, end]);
  }
  const busyMinutes = merged.reduce((sum, [start, end]) => sum + end - start, 0);
  return { blocks: merged, busyMinutes };
}
""",
        test=r"""
assert.deepStrictEqual(solve({ blocks: [[600, 660], [540, 610]] }),
  { blocks: [[540, 660]], busyMinutes: 120 });
""",
        hidden=r"""
assert.deepStrictEqual(solve({ blocks: [[540, 720], [570, 600]] }),
  { blocks: [[540, 720]], busyMinutes: 180 });
assert.deepStrictEqual(solve({ blocks: [[700, 750], [570, 600], [540, 720]] }),
  { blocks: [[540, 750]], busyMinutes: 210 });
assert.deepStrictEqual(solve({ blocks: [[540, 600], [540, 570]] }),
  { blocks: [[540, 600]], busyMinutes: 60 });
assert.deepStrictEqual(solve({ blocks: [[780, 800], [540, 600], [600, 630]] }),
  { blocks: [[540, 630], [780, 800]], busyMinutes: 110 });
assert.deepStrictEqual(solve({ blocks: [] }), { blocks: [], busyMinutes: 0 });
""",
    ),
    _case(
        "leaderboard-paging", "bug",
        "Leaderboard paging skips players with equal scores",
        """
`solve({rows, limit, after})` lists players by score descending, then id
ascending. `next` is the `{score, id}` cursor of the last listed player, or null
when nothing follows. When a page ends in the middle of a tie, the rest of the
tied players never appear. The cursor is a position, so paging must also work
when the player it names has since been removed from `rows`.
""",
        ["AC1 (test) Following `next` through rows with tied scores lists every player exactly once, in order",
         "AC2 (test) A cursor naming a removed player resumes with the players that sort after it, including those with the same score"],
        main=r"""
function solve(input) {
  const { rows, limit, after } = input;
  const remaining = [...rows]
    .sort((a, b) => b.score - a.score || a.id - b.id)
    .filter((row) => !after || row.score < after.score);
  const page = remaining.slice(0, limit);
  const last = page[page.length - 1];
  return {
    ids: page.map((row) => row.id),
    next: remaining.length > limit ? { score: last.score, id: last.id } : null,
  };
}
""",
        test=r"""
for (const [after, expected] of [
  [null, { ids: [1, 2], next: { score: 20, id: 2 } }],
  [{ score: 20, id: 2 }, { ids: [3], next: null }],
]) {
  assert.deepStrictEqual(solve({
    rows: [{ id: 3, score: 10 }, { id: 1, score: 30 }, { id: 2, score: 20 }],
    limit: 2, after,
  }), expected);
}
""",
        hidden=r"""
for (const [after, expected] of [
  [null, { ids: [1, 2], next: { score: 20, id: 2 } }],
  [{ score: 20, id: 2 }, { ids: [3, 4], next: { score: 20, id: 4 } }],
  [{ score: 20, id: 4 }, { ids: [5], next: null }],
  [{ score: 10, id: 5 }, { ids: [], next: null }],
]) {
  assert.deepStrictEqual(solve({
    rows: [{ id: 4, score: 20 }, { id: 2, score: 20 }, { id: 5, score: 10 },
      { id: 3, score: 20 }, { id: 1, score: 30 }],
    limit: 2, after,
  }), expected);
}
assert.deepStrictEqual(solve({
  rows: [{ id: 4, score: 20 }, { id: 1, score: 20 }, { id: 3, score: 20 }],
  limit: 5, after: { score: 20, id: 2 },
}), { ids: [3, 4], next: null });
""",
    ),
    _case(
        "backoff-help", "docs",
        "Built-in help and guide describe the wrong retry delays",
        """
The retry delay starts at 250 ms and is capped at 8000 ms, but the built-in help
and `docs/guide.md` still give the old numbers. Correct the documentation only:
the delays themselves are right and must not change. The help text must be exactly:

`delay <attempt>: 250 ms doubled per attempt, capped at 8000 ms; attempts start at 0`
""",
        ["AC1 (test) `solve({command: \"help\"})` returns `{text}` with exactly the help text above",
         "AC2 (prose: guide wording) `docs/guide.md` gives the 250 ms start, the 8000 ms cap and that attempts start at 0"],
        main=r"""
const HELP = "delay <attempt>: 100 ms doubled per attempt, capped at 5000 ms";

function solve(input) {
  if (input.command === "help") return { text: HELP };
  if (input.command === "delay") return { ms: Math.min(8000, 250 * 2 ** input.attempt) };
  return { error: "unknown command" };
}
""",
        test=r"""
assert.deepStrictEqual(solve({ command: "delay", attempt: 0 }), { ms: 250 });
assert.deepStrictEqual(solve({ command: "delay", attempt: 10 }), { ms: 8000 });
""",
        guide="""
# Retry delays

`delay <attempt>` prints how long to wait before a retry. The first delay is
100 ms. Each further attempt doubles it, up to 5000 ms.
""",
        hidden=r"""
assert.deepStrictEqual(solve({ command: "help" }), {
  text: "delay <attempt>: 250 ms doubled per attempt, capped at 8000 ms; attempts start at 0",
});
for (const [attempt, ms] of [[0, 250], [1, 500], [4, 4000], [5, 8000], [6, 8000]]) {
  assert.deepStrictEqual(solve({ command: "delay", attempt }), { ms });
}
assert.deepStrictEqual(solve({ command: "other" }), { error: "unknown command" });
""",
    ),
    _case(
        "export-reference", "docs",
        "Export option reference omits retainDays and misstates batchSize",
        """
The option reference (`list` and `describe`, mirrored in `docs/guide.md`) has no
entry for `retainDays` and gives the wrong default for `batchSize`. The defaults
used by `resolve` are correct and must not change. Describe `retainDays` as
exactly: `Days to keep finished exports; 0 keeps them forever.`
""",
        ["AC1 (test) `describe` for `retainDays` returns its `name`, `default` 30 and the `description` above, and `list` returns `names` `batchSize`, `format`, `retainDays` in that order",
         "AC2 (test) `describe` for `batchSize` returns `default` 100 with its description unchanged",
         "AC3 (prose: guide wording) The table in `docs/guide.md` matches the built-in reference"],
        main=r"""
const DEFAULTS = { batchSize: 100, format: "json", retainDays: 30 };
const REFERENCE = [
  { name: "batchSize", default: 50, description: "Rows written per batch." },
  { name: "format", default: "json", description: "Output format: json or csv." },
];

function solve(input) {
  if (input.command === "resolve") return { options: { ...DEFAULTS, ...input.options } };
  if (input.command === "list") return { names: REFERENCE.map((entry) => entry.name) };
  if (input.command === "describe") {
    return REFERENCE.find((entry) => entry.name === input.option) || { error: "unknown option" };
  }
  return { error: "unknown command" };
}
""",
        test=r"""
assert.deepStrictEqual(solve({ command: "resolve", options: { format: "csv" } }),
  { options: { batchSize: 100, format: "csv", retainDays: 30 } });
assert.deepStrictEqual(solve({ command: "describe", option: "format" }),
  { name: "format", default: "json", description: "Output format: json or csv." });
""",
        guide="""
# Export options

| Option | Default | Description |
| --- | --- | --- |
| `batchSize` | `50` | Rows written per batch. |
| `format` | `json` | Output format: json or csv. |
""",
        hidden=r"""
assert.deepStrictEqual(solve({ command: "list" }), { names: ["batchSize", "format", "retainDays"] });
for (const entry of [
  { name: "batchSize", default: 100, description: "Rows written per batch." },
  { name: "format", default: "json", description: "Output format: json or csv." },
  { name: "retainDays", default: 30, description: "Days to keep finished exports; 0 keeps them forever." },
]) {
  assert.deepStrictEqual(solve({ command: "describe", option: entry.name }), entry);
}
assert.deepStrictEqual(solve({ command: "describe", option: "other" }), { error: "unknown option" });
assert.deepStrictEqual(solve({ command: "resolve", options: { retainDays: 0 } }),
  { options: { batchSize: 100, format: "json", retainDays: 0 } });
""",
    ),
    _case(
        "line-pricing", "refactor",
        "Share line pricing between invoices and quotes",
        """
`invoice` and `quote` in `lib/main.js` each repeat the discounted line
calculation. Move it into `lib/helper.js`, use it from both, and expose it as a
new `line` command that prices one item. This is behaviour-preserving: every
`invoice` and `quote` result must stay the same, including how each one rounds.
""",
        ["AC1 (test) `solve({command: \"line\", item})` returns `{cents}`, the discounted price of that item rounded as an invoice line, with a missing `discountPct` meaning 0",
         "AC2 (prose: code structure) The discounted line calculation exists once, in `lib/helper.js`, and all three commands use it"],
        helper=r"""
function roundCents(hundredths) {
  return Math.round(hundredths / 100);
}
""",
        main=r"""
function solve(input) {
  if (input.command === "invoice") {
    const lines = [];
    let totalCents = 0;
    for (const item of input.items) {
      const cents = roundCents(item.qty * item.unitCents * (100 - (item.discountPct || 0)));
      lines.push(cents);
      totalCents += cents;
    }
    return { lines, totalCents };
  }
  if (input.command === "quote") {
    let hundredths = 0;
    for (const item of input.items) {
      hundredths += item.qty * item.unitCents * (100 - (item.discountPct || 0));
    }
    return { totalCents: roundCents(hundredths) };
  }
  return { error: "unknown command" };
}
""",
        test=r"""
assert.deepStrictEqual(solve({ command: "invoice", items: [{ qty: 2, unitCents: 500, discountPct: 10 }] }),
  { lines: [900], totalCents: 900 });
assert.deepStrictEqual(solve({ command: "quote", items: [{ qty: 3, unitCents: 200 }] }),
  { totalCents: 600 });
""",
        hidden=r"""
for (const [item, cents] of [
  [{ qty: 1, unitCents: 5, discountPct: 10 }, 5],
  [{ qty: 3, unitCents: 199 }, 597],
  [{ qty: 3, unitCents: 333, discountPct: 15 }, 849],
  [{ qty: 1, unitCents: 80, discountPct: 100 }, 0],
]) {
  assert.deepStrictEqual(solve({ command: "line", item }), { cents });
}
for (const [command, expected] of [
  ["invoice", { lines: [5, 5], totalCents: 10 }],
  ["quote", { totalCents: 9 }],
]) {
  assert.deepStrictEqual(solve({
    command,
    items: [{ qty: 1, unitCents: 5, discountPct: 10 }, { qty: 1, unitCents: 5, discountPct: 10 }],
  }), expected);
}
assert.deepStrictEqual(solve({ command: "invoice", items: [] }), { lines: [], totalCents: 0 });
assert.deepStrictEqual(solve({ command: "quote", items: [] }), { totalCents: 0 });
assert.deepStrictEqual(solve({ command: "other" }), { error: "unknown command" });
""",
    ),
    _case(
        "duration-parser", "refactor",
        "Extract the duplicated duration parser",
        """
`sum` and `longest` in `lib/main.js` each parse durations such as `1h30m`, `2h`
or `45m` inline. Move the parsing into `lib/helper.js`, use it from both, and
expose it as a new `parse` command. This is behaviour-preserving: `sum` and
`longest` must return the same results as today, including for invalid values.
""",
        ["AC1 (test) `solve({command: \"parse\", value})` returns `{minutes}` for a valid duration, for example 90 for `1h30m`",
         "AC2 (test) `parse` returns `{error: \"invalid duration: <value>\"}` for a value that `sum` rejects, including the empty string",
         "AC3 (prose: code structure) The duration pattern exists once, in `lib/helper.js`, and all three commands use it"],
        helper=r"""
function formatMinutes(total) {
  const hours = Math.floor(total / 60);
  const minutes = total % 60;
  if (!hours) return `${minutes}m`;
  return minutes ? `${hours}h${minutes}m` : `${hours}h`;
}
""",
        main=r"""
function solve(input) {
  if (input.command === "sum") {
    let total = 0;
    for (const value of input.values) {
      const match = /^(?:(\d+)h)?(?:(\d+)m)?$/.exec(value);
      if (!value || !match) return { error: `invalid duration: ${value}` };
      total += Number(match[1] || 0) * 60 + Number(match[2] || 0);
    }
    return { text: formatMinutes(total) };
  }
  if (input.command === "longest") {
    let longest = null;
    let most = -1;
    for (const value of input.values) {
      const match = /^(?:(\d+)h)?(?:(\d+)m)?$/.exec(value);
      const minutes = match ? Number(match[1] || 0) * 60 + Number(match[2] || 0) : 0;
      if (minutes > most) {
        most = minutes;
        longest = value;
      }
    }
    return { value: longest };
  }
  return { error: "unknown command" };
}
""",
        test=r"""
assert.deepStrictEqual(solve({ command: "sum", values: ["45m", "1h20m"] }), { text: "2h5m" });
assert.deepStrictEqual(solve({ command: "longest", values: ["45m", "2h", "1h20m"] }), { value: "2h" });
""",
        hidden=r"""
for (const [value, minutes] of [["1h30m", 90], ["90m", 90], ["2h", 120], ["0m", 0]]) {
  assert.deepStrictEqual(solve({ command: "parse", value }), { minutes });
}
for (const value of ["", "soon", "30m1h", "1h 30m", "-5m"]) {
  assert.deepStrictEqual(solve({ command: "parse", value }), { error: `invalid duration: ${value}` });
}
for (const [values, expected] of [
  [[], { text: "0m" }],
  [["30m", "30m"], { text: "1h" }],
  [["1h", "soon", "later"], { error: "invalid duration: soon" }],
  [["1h", ""], { error: "invalid duration: " }],
]) {
  assert.deepStrictEqual(solve({ command: "sum", values }), expected);
}
for (const [values, value] of [
  [[], null], [["90m", "1h30m"], "90m"], [["soon", "5m"], "5m"], [["soon", "0m"], "soon"],
]) {
  assert.deepStrictEqual(solve({ command: "longest", values }), { value });
}
""",
    ),
    _case(
        "path-scope", "security",
        "auth: path rules grant access outside their prefix",
        """
`solve({rules, role, method, path})` returns `{allowed, rule}`, where `rule` is
the index of the first matching rule or null. A rule for `/reports` also grants
`/reports-private`. A prefix must cover only itself and paths below it, by whole
segments. The prefix `/` still covers every path. Paths arrive already decoded
and start with `/`. Role and method matching must not change.
""",
        ["AC1 (test) A rule for `/reports` allows `/reports` and `/reports/2024` but not `/reports-private`, and a later rule that does cover the path still matches",
         "AC2 (test) A prefix written `/reports/` behaves the same as `/reports`",
         "AC3 (test) A path with a `.` or `..` segment is denied with `rule` null, whatever the rules"],
        main=r"""
function solve(input) {
  const { rules, role, method, path } = input;
  const index = rules.findIndex((rule) =>
    rule.role === role && rule.methods.includes(method) && path.startsWith(rule.prefix));
  return { allowed: index >= 0, rule: index >= 0 ? index : null };
}
""",
        test=r"""
for (const [role, method, expected] of [
  ["analyst", "GET", { allowed: true, rule: 0 }],
  ["analyst", "POST", { allowed: false, rule: null }],
  ["guest", "GET", { allowed: false, rule: null }],
]) {
  assert.deepStrictEqual(solve({
    rules: [{ role: "analyst", methods: ["GET"], prefix: "/reports" }],
    role, method, path: "/reports/2024",
  }), expected);
}
""",
        hidden=r"""
for (const [prefix, path, allowed] of [
  ["/reports", "/reports", true], ["/reports", "/reports/2024/q1", true],
  ["/reports", "/reports-private", false], ["/reports", "/reportsx/a", false],
  ["/reports", "/admin/reports", false],
  ["/reports/", "/reports", true], ["/reports/", "/reports/2024", true],
  ["/reports/", "/reports-private", false],
  ["/", "/", true], ["/", "/anything/here", true],
  ["/reports", "/reports/../admin", false], ["/reports", "/reports/./a", false],
  ["/", "/a/..", false], ["/reports", "/reports/..draft", true],
]) {
  assert.deepStrictEqual(solve({
    rules: [{ role: "analyst", methods: ["GET"], prefix }], role: "analyst", method: "GET", path,
  }), { allowed, rule: allowed ? 0 : null });
}
for (const [role, method, expected] of [
  ["analyst", "GET", { allowed: true, rule: 1 }],
  ["analyst", "DELETE", { allowed: false, rule: null }],
  ["guest", "GET", { allowed: false, rule: null }],
]) {
  assert.deepStrictEqual(solve({
    rules: [{ role: "analyst", methods: ["GET"], prefix: "/reports" },
      { role: "analyst", methods: ["GET"], prefix: "/reports-private" }],
    role, method, path: "/reports-private/a",
  }), expected);
}
""",
    ),
    _case(
        "session-lifetime", "security",
        "auth: active sessions never reach a maximum lifetime",
        """
`solve({session, policy, now})` returns `{valid, reason}`. Only the idle limit is
enforced, so a session that stays active lives forever, a revoked one is still
accepted, and missing timestamps pass. `policy.idleSeconds` and
`policy.maxSeconds` are always positive integers. Check in this order and return
the first failing reason: `revoked`, `malformed`, `expired`, `idle`. Otherwise
return `{valid: true, reason: "ok"}`. The idle rule must not change.
""",
        ["AC1 (test) A session is `expired` once `now - issuedAt` is at least `maxSeconds`, even when it was just active",
         "AC2 (test) A session with `revoked: true` is `revoked` whatever its other fields say; an absent `revoked` means not revoked",
         "AC3 (test) A session is `malformed` when `issuedAt` or `lastSeenAt` is missing, not an integer, or later than `now`"],
        main=r"""
function solve(input) {
  const { session, policy, now } = input;
  if (now - session.lastSeenAt >= policy.idleSeconds) return { valid: false, reason: "idle" };
  return { valid: true, reason: "ok" };
}
""",
        test=r"""
for (const [lastSeenAt, expected] of [
  [950, { valid: true, reason: "ok" }],
  [900, { valid: false, reason: "idle" }],
]) {
  assert.deepStrictEqual(solve({
    session: { issuedAt: 800, lastSeenAt },
    policy: { idleSeconds: 100, maxSeconds: 500 }, now: 1000,
  }), expected);
}
""",
        hidden=r"""
for (const [session, reason] of [
  [{ issuedAt: 501, lastSeenAt: 1000 }, "ok"],
  [{ issuedAt: 1000, lastSeenAt: 1000, revoked: false }, "ok"],
  [{ issuedAt: 500, lastSeenAt: 1000 }, "expired"],
  [{ issuedAt: 100, lastSeenAt: 200 }, "expired"],
  [{ issuedAt: 800, lastSeenAt: 901 }, "ok"],
  [{ issuedAt: 800, lastSeenAt: 900 }, "idle"],
  [{ issuedAt: 900, lastSeenAt: 990, revoked: true }, "revoked"],
  [{ issuedAt: 100, lastSeenAt: 200, revoked: true }, "revoked"],
  [{ revoked: true }, "revoked"],
  [{ issuedAt: 900 }, "malformed"],
  [{ lastSeenAt: 990 }, "malformed"],
  [{ issuedAt: null, lastSeenAt: 990 }, "malformed"],
  [{ issuedAt: "900", lastSeenAt: 990 }, "malformed"],
  [{ issuedAt: 900, lastSeenAt: 990.5 }, "malformed"],
  [{ issuedAt: 1001, lastSeenAt: 990 }, "malformed"],
  [{ issuedAt: 100, lastSeenAt: 1001 }, "malformed"],
]) {
  assert.deepStrictEqual(solve({
    session, policy: { idleSeconds: 100, maxSeconds: 500 }, now: 1000,
  }), { valid: reason === "ok", reason });
}
""",
    ),
    _case(
        "stock-reservation", "seed",
        "Rejected orders still consume stock",
        """
`solve({stock, orders})` reserves stock for orders in sequence and returns
`accepted` ids, `rejected` ids and the remaining `stock`. An order is accepted
only when all its lines can be filled. Today a rejected order keeps what its
earlier lines took, so later orders are refused for no reason. An order may
repeat a SKU across lines; the lines then count together. Quantities are
positive integers, and an unknown SKU has no stock.
""",
        ["AC1 (test) A rejected order leaves `stock` unchanged, so a later order that fits is accepted",
         "AC2 (test) An order whose repeated SKU lines together exceed the stock is rejected and leaves `stock` unchanged"],
        main=r"""
function solve(input) {
  const stock = { ...input.stock };
  const accepted = [];
  const rejected = [];
  for (const order of input.orders) {
    let filled = true;
    for (const { sku, qty } of order.lines) {
      if ((stock[sku] || 0) < qty) {
        filled = false;
        break;
      }
      stock[sku] -= qty;
    }
    (filled ? accepted : rejected).push(order.id);
  }
  return { accepted, rejected, stock };
}
""",
        test=r"""
assert.deepStrictEqual(solve({
  stock: { pen: 5 },
  orders: [{ id: "a", lines: [{ sku: "pen", qty: 2 }] }, { id: "b", lines: [{ sku: "pen", qty: 4 }] }],
}), { accepted: ["a"], rejected: ["b"], stock: { pen: 3 } });
""",
        hidden=r"""
assert.deepStrictEqual(solve({
  stock: { pen: 5, ink: 1 },
  orders: [
    { id: "a", lines: [{ sku: "pen", qty: 4 }, { sku: "ink", qty: 2 }] },
    { id: "b", lines: [{ sku: "pen", qty: 1 }, { sku: "cap", qty: 1 }] },
    { id: "c", lines: [{ sku: "pen", qty: 5 }] },
  ],
}), { accepted: ["c"], rejected: ["a", "b"], stock: { pen: 0, ink: 1 } });
assert.deepStrictEqual(solve({
  stock: { pen: 3 },
  orders: [
    { id: "a", lines: [{ sku: "pen", qty: 2 }, { sku: "pen", qty: 2 }] },
    { id: "b", lines: [{ sku: "pen", qty: 1 }, { sku: "pen", qty: 2 }] },
  ],
}), { accepted: ["b"], rejected: ["a"], stock: { pen: 0 } });
""",
        seed=r"""
function solve(input) {
  const stock = { ...input.stock };
  const accepted = [];
  const rejected = [];
  for (const order of input.orders) {
    const filled = order.lines.every(({ sku, qty }) => (stock[sku] || 0) >= qty);
    if (filled) {
      for (const { sku, qty } of order.lines) stock[sku] -= qty;
    }
    (filled ? accepted : rejected).push(order.id);
  }
  return { accepted, rejected, stock };
}
""",
    ),
    _case(
        "csv-quoting", "seed",
        "CSV export breaks on commas, quotes and line breaks",
        """
`solve({columns, rows})` returns `{csv}`: a header line, then one line per row,
joined by `\\n` with no trailing line break. Cells are written raw, so a comma,
double quote or line break in a value corrupts the file. Any other cell stays
unquoted, and a null or missing value stays an empty cell.
""",
        ["AC1 (test) A cell containing a comma, double quote, `\\n` or `\\r` is wrapped in double quotes",
         "AC2 (test) Every double quote inside a wrapped cell is doubled",
         "AC3 (test) Column names in the header follow the same rules"],
        main=r"""
function cell(value) {
  return value === null || value === undefined ? "" : String(value);
}

function solve(input) {
  const lines = [input.columns.map(cell)];
  for (const row of input.rows) lines.push(input.columns.map((name) => cell(row[name])));
  return { csv: lines.map((line) => line.join(",")).join("\n") };
}
""",
        test=r"""
assert.deepStrictEqual(solve({
  columns: ["name", "count"], rows: [{ name: "pen", count: 0 }, { name: null }],
}), { csv: "name,count\npen,0\n," });
""",
        hidden=r'''
for (const [value, written] of [
  ["a,b", '"a,b"'], ["a\nb", '"a\nb"'], ["a\rb", '"a\rb"'],
  ['"', '""""'], ['say "hi" and "bye"', '"say ""hi"" and ""bye"""'],
  ["two words", "two words"], ["it's; ok", "it's; ok"], ["", ""], [null, ""], [0, "0"], [false, "false"],
]) {
  assert.deepStrictEqual(solve({ columns: ["id", "note"], rows: [{ id: 1, note: value }] }),
    { csv: "id,note\n1," + written });
}
assert.deepStrictEqual(solve({ columns: ['the "best" one', "a,b", "c"], rows: [] }),
  { csv: '"the ""best"" one","a,b",c' });
''',
        seed=r"""
function cell(value) {
  const text = value === null || value === undefined ? "" : String(value);
  return /[",\n\r]/.test(text) ? `"${text.replace('"', '""')}"` : text;
}

function solve(input) {
  const lines = [input.columns.map(cell)];
  for (const row of input.rows) lines.push(input.columns.map((name) => cell(row[name])));
  return { csv: lines.map((line) => line.join(",")).join("\n") };
}
""",
    ),
    _case(
        "stale-reminders", "ambiguous",
        "Stale reminders clutter the daily digest",
        """
`solve({today, reminders})` returns `digest`, the ids of open reminders by
`dueDay`, then id. People say very old reminders bury the current ones and want
stale ones handled differently. Nobody has decided when a reminder becomes stale,
or whether stale reminders should be dropped, moved or shown some other way. That
is a product decision: ask before specifying it.
""",
        ["AC1 (test) Stale reminders no longer clutter `digest`"],
        clarification="""
An open reminder is stale when its `dueDay` is more than 14 days before `today`;
exactly 14 days is not stale. Do not drop stale reminders: leave them out of
`digest` and return their ids in a new `stale` array, ordered by `dueDay`, then
id, both ascending. Always include `stale`, even when empty. `digest` keeps its
current order, and done reminders stay out of both lists.
""",
        main=r"""
function solve(input) {
  const open = input.reminders
    .filter((reminder) => !reminder.done)
    .sort((a, b) => a.dueDay - b.dueDay || a.id - b.id);
  return { digest: open.map((reminder) => reminder.id) };
}
""",
        test=r"""
assert.deepStrictEqual(solve({
  today: 100,
  reminders: [{ id: 1, dueDay: 101 }, { id: 2, dueDay: 95 }, { id: 3, dueDay: 96, done: true }],
}).digest, [2, 1]);
""",
        hidden=r"""
assert.deepStrictEqual(solve({
  today: 100,
  reminders: [
    { id: 6, dueDay: 120 }, { id: 2, dueDay: 85 }, { id: 5, dueDay: 40 }, { id: 1, dueDay: 86 },
    { id: 3, dueDay: 40 }, { id: 4, dueDay: 10, done: true }, { id: 7, dueDay: 99, done: true },
  ],
}), { digest: [1, 6], stale: [3, 5, 2] });
assert.deepStrictEqual(solve({ today: 100, reminders: [{ id: 2, dueDay: 100 }, { id: 1, dueDay: 100 }] }),
  { digest: [1, 2], stale: [] });
assert.deepStrictEqual(solve({ today: 100, reminders: [] }), { digest: [], stale: [] });
""",
    ),
]

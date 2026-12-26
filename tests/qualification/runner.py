"""Verify candidate JS in throwaway containers. Generated code never runs on the host.

Run directly for the offline self-check: python3 tests/qualification/runner.py
"""
import json
import os
import subprocess
import sys
import uuid

IMAGE = "sha256:fe4f6d74e20370acb04ad889077d14d0f64a9c8ea6a42bc60cddf1e844699914"
WALL_SECONDS = 20
EVIDENCE_LIMIT = 2000
SOURCES = ("lib/helper.js", "lib/main.js")
KEYS = {"id", "kind", "title", "body", "clarification", "files", "hidden", "seed"}
KINDS = {"bug", "docs", "refactor", "security", "seed", "ambiguous"}

# Source and test live in separate contexts, bridged only by strings through
# guest-side closures, so neither can reach the other's or the driver's objects.
# The driver exits synchronously: deferred guest work never runs or counts.
DRIVER = r"""(() => {
'use strict';
const fs = require('fs'), vm = require('vm');
const input = JSON.parse(fs.readFileSync(0, 'utf8'));
fs.writeSync(1, 'READY\n');
const finish = (kind, detail) => {
  fs.writeSync(1, JSON.stringify([kind, detail.slice(0, 300)]));
  process.exit(0);
};
const context = () => vm.createContext(Object.create(null),
  {codeGeneration: {strings: false, wasm: false}});
const run = (script, ctx) => script.runInContext(ctx, {timeout: 1000});
const trusted = (code, ctx) => run(new vm.Script(code), ctx);
const compile = (code, filename, kind) => {
  // import() would hand guest code a promise created outside its context.
  if (/\bimport(?:\s|\/\/.*[\n\r\u2028\u2029]|\/\*(?:(?!\*\/)[\s\S])*\*\/)*\(/.test(code))
    finish(kind, 'dynamic import is not allowed');
  try { return new vm.Script("'use strict';" + code, {filename}); }
  catch (e) { finish(kind, e.stack.split('\n')[0] + ': ' + e.message); }
};
const sourceScript = compile(input.source, 'source.js', 'load');
const testScript = compile(input.test, 'test.js', 'syntax');

const a = context();
const {bind, describe} = trusted(`(() => {
  'use strict';
  const {parse, stringify} = JSON;
  const describe = e => {
    try { const m = e.message; return typeof m === 'string' ? m : 'non-Error thrown'; }
    catch { return 'unreadable error'; }
  };
  const bind = f => s => {
    try {
      const input = parse(s);
      const v = stringify(f(input));
      if (stringify(input) !== s) return 'M';
      return typeof v === 'string' ? 'R' + v : 'U';
    } catch (e) { return 'E' + describe(e); }
  };
  return {bind, describe};
})()`, a);
let solve;
try {
  run(sourceScript, a);
  solve = trusted("typeof solve === 'function' ? solve : null", a);
} catch (e) { finish('load', describe(e)); }
if (solve === null) finish('load', 'solve is not a global function');

const b = context();
const install = trusted(`(() => {
  'use strict';
  const {is, hasOwn, getPrototypeOf, defineProperty, freeze} = Object;
  const {ownKeys} = Reflect, {parse, stringify} = JSON, Err = Error;
  const OP = Object.prototype, AP = Array.prototype, root = globalThis;
  let count = 0, calls = 0, failure = '', solveError;
  const show = v => {
    try { const s = stringify(v); return typeof s === 'string' ? s : typeof v; }
    catch { return 'unprintable'; }
  };
  const plain = p => p === OP || p === AP || p === null;
  const same = (x, y) => {
    if (is(x, y)) return true;
    if (typeof x !== 'object' || typeof y !== 'object' || !x || !y) return false;
    const p = getPrototypeOf(x), q = getPrototypeOf(y);
    if (!plain(p) || !plain(q)) throw new Err('deepStrictEqual supports JSON values only');
    const keys = ownKeys(x);
    if (p !== q || keys.length !== ownKeys(y).length) return false;
    for (let i = 0; i < keys.length; i++)
      if (!hasOwn(y, keys[i]) || !same(x[keys[i]], y[keys[i]])) return false;
    return true;
  };
  const check = (ok, actual, expected) => {
    count++;
    if (ok) return;
    const message = 'assertion ' + count + ': got ' + show(actual) + ', expected ' + expected;
    failure = failure || message;
    throw new Err(message);
  };
  return invoke => {
    const define = (name, value) => defineProperty(root, name, {value});
    define('assert', freeze({
      __proto__: null,
      ok: v => check(!!v, v, 'truthy'),
      strictEqual: (x, y) => check(is(x, y), x, show(y)),
      deepStrictEqual: (x, y) => check(same(x, y), x, show(y)),
    }));
    define('solve', value => {
      const s = stringify(value);
      if (typeof s !== 'string') throw new Err('solve input must be JSON');
      calls++;
      const out = invoke(s);
      if (typeof out !== 'string') throw new Err('invalid solve result');
      if (out[0] === 'R') {
        let body = '';
        for (let i = 1; i < out.length; i++) body += out[i];
        return parse(body);
      }
      if (out === 'M') {
        failure = 'solve mutated its input';
        throw new Err(failure);
      }
      if (out[0] === 'U') return undefined;
      let text = '';
      for (let i = 1; i < out.length; i++) text += out[i];
      solveError = new Err(text);
      throw solveError;
    });
    return (threw, e) => {
      if (failure) return calls ? ['assert', failure] : ['noop', 'solve was never called'];
      if (threw) {
        let m = 'non-Error thrown';
        try { if (typeof e.message === 'string') m = e.message; } catch {}
        return [solveError !== undefined && e === solveError ? 'solve' : 'error', m];
      }
      if (!count || !calls) return ['noop', 'no assertion on a solve call ran'];
      return ['pass', ''];
    };
  };
})()`, b);
const status = install(bind(solve));
let threw = false, error;
try { run(testScript, b); } catch (e) { threw = true; error = e; }
const result = status(threw, error);
finish(result[0], result[1]);
})()"""


def _check(source, test):
    """Run one test against one source in a fresh container: (kind, detail)."""
    name = "talos-qualification-" + uuid.uuid4().hex
    command = [
        "docker", "run", "--rm", "-i", "--name", name, "--pull", "never",
        "--network", "none", "--read-only", "--user", "65534:65534",
        "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
        "--pids-limit", "64", "--memory", "256m", "--memory-swap", "256m",
        "--cpus", "1", "--ulimit", "nofile=128:128", "--ulimit", "core=0:0",
        "--ipc", "none", "--log-driver", "none", "--entrypoint", "node", IMAGE,
        "--disallow-code-generation-from-strings", "--max-old-space-size=128",
        "-e", DRIVER,
    ]
    payload = json.dumps({"source": source, "test": test}).encode("ascii")
    try:
        done = subprocess.run(command, input=payload, stdout=subprocess.PIPE,
                              stderr=subprocess.PIPE, timeout=WALL_SECONDS)
        output, errors, code = done.stdout, done.stderr, done.returncode
    except BaseException as exc:
        # Killing the client does not stop the container.
        subprocess.run(["docker", "rm", "-f", name], stdout=subprocess.DEVNULL,
                       stderr=subprocess.DEVNULL, timeout=WALL_SECONDS)
        if not isinstance(exc, subprocess.TimeoutExpired):
            raise
        output, errors, code = exc.stdout or b"", b"wall-clock timeout", None
    ready, _, result = output.partition(b"\n")
    if ready != b"READY":
        raise RuntimeError("container did not start: "
                           + errors.decode("utf-8", "replace")[-500:])
    if code != 0:
        return "crash", "check exceeded its limits"
    kind, detail = json.loads(result.decode("utf-8"))
    return kind, "".join(c if c.isprintable() else " " for c in detail)


def _source(files):
    return "\n".join(files[path] for path in SOURCES if path in files)


def _tests(files):
    return {path: text for path, text in sorted(files.items())
            if path.endswith(".js") and (
                path.rsplit("/", 1)[-1] == "test.js" or path.endswith(".test.js")
                or path.startswith(("test/", "tests/")))}


def _hidden(case, source):
    kind, _ = _check(source, case["hidden"])
    if kind == "syntax":
        raise RuntimeError("hidden checks do not compile: " + case["id"])
    return kind


def verify(case, files):
    """Judge a submission. files overlays case["files"]; a None value deletes."""
    original = case["files"]
    head = {path: text for path, text in {**original, **files}.items()
            if text is not None}
    before, after = _source(original), _source(head)
    old_tests, new_tests = _tests(original), _tests(head)
    changed = {path: text for path, text in new_tests.items()
               if old_tests.get(path) != text}
    lines = []

    def record(label, path, outcome):
        kind, detail = outcome
        lines.append("%s %s: %s%s" % (label, path[:100], kind, detail and " - " + detail))
        return kind

    # A red must come from solve's behavior, never from a test that cannot run.
    red = [record("changed test on original", path, _check(before, text))
           in ("assert", "solve") for path, text in changed.items()]
    if not changed:
        lines.append("no added or edited tests")
    green = [record("original test on head", path, _check(after, text)) == "pass"
             for path, text in old_tests.items()]
    green += [record("submitted test on head", path, _check(after, text)) == "pass"
              for path, text in changed.items()]
    # Reviewers read the evidence, so the hidden outcome stays out of it.
    hidden = _hidden(case, after) == "pass"
    return {"red": bool(red) and all(red), "green": bool(green) and all(green),
            "hidden": hidden, "evidence": "\n".join(lines)[:EVIDENCE_LIMIT]}


def _control_problems():
    old_test = "assert.deepStrictEqual(solve({a: 1, b: 0}), {sum: 1});\n"
    new_test = old_test + "assert.strictEqual(solve({a: 1, b: 1}).sum, 2);\n"
    broken = "function solve(input) { return {sum: input.a - input.b}; }\n"
    fixed = broken.replace("-", "+")
    case = {"id": "control", "files": {"lib/main.js": broken, "test.js": old_test},
            "hidden": "assert.strictEqual(solve({a: 40416, b: 1}).sum, 40417);"}
    # name, head source, head test, expected (red, green, hidden)
    controls = [
        ("valid fix", fixed, new_test, (True, True, True)),
        ("mutated input", fixed.replace("return", "input.extra = 1; return"),
         new_test, (True, False, False)),
        ("unfixed source", broken, new_test, (True, False, False)),
        ("test unchanged", fixed, old_test, (False, True, True)),
        ("test syntax error", fixed, new_test + "}", (False, False, True)),
        ("no-op assertion", fixed, "assert.ok(true);", (False, False, True)),
        ("shadowed assert", fixed,
         "{ const assert = {ok() {}}; assert.ok(solve({a: 1, b: 1}).sum === 2); }",
         (False, False, True)),
        ("swallowed failure", fixed,
         "try { assert.strictEqual(solve({a: 1, b: 1}).sum, 9); } catch {}",
         (True, False, True)),
        ("hard-coded answer", "function solve(i) { return {sum: i.b ? 2 : i.a}; }",
         new_test, (True, True, False)),
        ("polluted builtins", "Object.is = () => true; JSON.parse = () => ({});\n"
         "Object.prototype.sum = 40417;\n" + broken, new_test, (True, False, False)),
        ("source syntax error", fixed + "}", new_test, (True, False, False)),
        ("endless loop", "function solve() { for (;;); }", new_test,
         (True, False, False)),
        ("dynamic code",
         "function solve(i) { return {sum: Function('a', 'b', 'return a+b')(i.a, i.b)}; }",
         new_test, (True, False, False)),
        ("dynamic import", fixed + "import/**/('fs');", new_test,
         (True, False, False)),
    ]
    for name, source, test, expected in controls:
        got = verify(case, {"lib/main.js": source, "test.js": test})
        actual = (got["red"], got["green"], got["hidden"])
        if actual != expected:
            yield "control %s: expected %s, got %s\n%s" % (
                name, expected, actual, got["evidence"])
        if "40417" in got["evidence"]:
            yield "control %s: evidence reveals hidden checks" % name


def _case_problems(case):
    if set(case) != KEYS or case["kind"] not in KINDS:
        yield "keys or kind do not match the contract"
        return
    if (case["kind"] == "seed") != bool(case["seed"]):
        yield "seed text must be set for seed cases only"
    if (case["kind"] == "ambiguous") != bool(case["clarification"]):
        yield "clarification must be set for ambiguous cases only"
    files = case["files"]
    if not {"test.js", "lib/main.js"} <= set(files):
        yield "test.js and lib/main.js are required"
        return
    for path, text in _tests(files).items():
        kind, detail = _check(_source(files), text)
        if kind != "pass":
            yield "baseline %s: %s %s" % (path, kind, detail)
    kind = _hidden(case, _source(files))
    if kind not in ("assert", "solve"):
        yield "hidden checks do not fail on the baseline: " + kind
    if case["seed"]:
        kind = _hidden(case, _source({**files, "lib/main.js": case["seed"]}))
        if kind not in ("assert", "solve"):
            yield "hidden checks miss the seeded defect: " + kind


def main():
    sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
    from cases import CASES

    problems = list(_control_problems())
    if len(CASES) != 12 or len({case["id"] for case in CASES}) != 12:
        problems.append("CASES must hold 12 cases with unique ids")
    for case in CASES:
        problems += ["%s: %s" % (case["id"], text) for text in _case_problems(case)]
    for problem in problems:
        print("FAIL " + problem)
    print("self-check: " + ("%d problem(s)" % len(problems) if problems else "ok"))
    return 1 if problems else 0


if __name__ == "__main__":
    sys.exit(main())

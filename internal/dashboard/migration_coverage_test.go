package dashboard

import (
	"context"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/projectmap"
)

// Exercise the shipped app against the native server. The live-update tests'
// DOM and clock let us hold a POST while another user action or redraw runs.
func TestMigrationDashboardEditor(t *testing.T) {
	f := newLiveFixture(t)
	entries, err := projectmap.Entries(f.home)
	if err != nil {
		t.Fatal(err)
	}
	// Bring the fixture's second registered checkout back for a cross-project move.
	other := entries["acme/gone"].Root
	if err := os.Rename(other+"-moved", other); err != nil {
		t.Fatal(err)
	}
	global := f.userFile()
	f.write(global, `{"agents":{"model":"sonnet"},"notifications":{"events":["merged","blocked"]}}`)
	origin, client := f.serve(true)
	u, err := url.Parse(origin)
	if err != nil {
		t.Fatal(err)
	}
	var cookies []string
	for _, c := range client.Jar.Cookies(u) {
		cookies = append(cookies, c.String())
	}
	box := t.TempDir()
	app := filepath.Join(box, "app.js")
	body, _ := f.ask(client, "GET", origin+"/app.js", 200, "", nil)
	f.write(app, body)
	run := func(name, script string) {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, "node", "--input-type=module", "-", os.DevNull, app)
			cmd.Dir = box
			cmd.Env = []string{"HOME=" + box, "PATH=/usr/bin:/bin", "ORIGIN=" + origin, "COOKIE=" + strings.Join(cookies, "; "),
				"GLOBAL=" + global, "PROJECT=" + filepath.Join(f.root, "talos.pipeline.json"), "OTHER=" + filepath.Join(other, "talos.pipeline.json"),
				"SAVED=" + filepath.Join(f.home, "maps", entries["acme/widget"].File)}
			cmd.Stdin = strings.NewReader(strings.ReplaceAll(retiredIDocument, "ˋ", "`") + editorSession + script)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("dashboard interaction: %v\n%s", err, out)
			}
		})
	}
	run("navigation", dashboardNavigation)
	run("live-run", editorLiveRun)
	for _, file := range []string{filepath.Join(f.root, ".git", "talos", "lanes", "1.json"), filepath.Join(f.home, "run-control", "active", strings.Repeat("a", 32))} {
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
	}
	run("save-targets", editorSaveTargets)
	run("held-draft-and-save", editorHeldDraft)
	f.write(global, `{"verify":{"qa_mode":"local"}}`)
	run("move-and-clear", editorClearMove)
	run("two-project-save", editorSaveMove)
}

const editorSession = `
import assert from "node:assert/strict";
const { ORIGIN, COOKIE, GLOBAL, PROJECT, OTHER, SAVED } = process.env;
const project = "/project/acme/widget", dashboard = "/map/acme-widget.html";
const json = file => JSON.parse(fs.readFileSync(file, "utf8"));
async function get(route) {
  const response = await fetch(ORIGIN + route, { headers: { Cookie: COOKIE } });
  assert.equal(response.status, 200, route);
  return response.text();
}
const store = new Map();
const changes = () => JSON.parse(store.get("talos-draft") || "[]").map(([, e]) => e.change);
const posts = [];
async function reply(route, status = 200) {
  const index = posts.findIndex(p => p.route === route);
  assert.notEqual(index, -1, "missing POST " + route);
  const [{ init, resolve }] = posts.splice(index, 1);
  const response = await fetch(ORIGIN + route, { ...init, headers: { ...init.headers, Cookie: COOKIE, Origin: ORIGIN } });
  const body = await response.json();
  assert.equal(response.status, status, route + ": " + JSON.stringify(body));
  resolve({ json: async () => body });
  await flush();
}
// Keep one tab's sessionStorage across page changes. Supply the form APIs the
// live-update DOM doesn't use, including textarea's ignored first newline.
Object.defineProperty(Element.prototype, "selected", { set(value) { this.picked = value; } });
Element.prototype.add = function(option) { this.append(option); };
Element.prototype.dispatchEvent = function(event) { fire(this.ownerDocument, event.type, this); };
async function open(route) {
  const {document, window, loads} = load(await get(route), {scripts: []});
  const q = selector => document.querySelector(selector);
  for (const area of document.querySelectorAll("textarea")) area.textContent = area.textContent.replace(/^\n/, "");
  for (const select of document.querySelectorAll("select")) select.value = select.options[select.selectedIndex]?.value || "";
  const clock = fakeClock();
  vm.runInNewContext(APP, {
    document, window, Event, ...clock,
    Option: function(label, value) {
      const option = document.createElement("option");
      option.textContent = label; option.value = value;
      return option;
    },
    location: {hash: "", reload: () => loads.push("reload")},
    sessionStorage: {getItem: k => store.get(k) ?? null, setItem: (k,v) => store.set(k,v), removeItem: k => store.delete(k)},
    fetch: (route, init) => new Promise(resolve => posts.push({route, init, resolve})),
  });
  const click = selector => fire(document, "click", q(selector));
  const input = (selector, value) => {
    const field = q(selector);
    assert.ok(!field.disabled && !field.readOnly, selector);
    field.value = value;
    fire(document, field.tag === "select" ? "change" : "input", field);
  };
  return {q, click, input, clock, loads};
}
`

// test-dashboard-redesign.sh AC7: the same project is selected from either
// side of the dashboard/settings pair, including in the static map.
const dashboardNavigation = `
for (const [route, current, other] of [["/", "/", "/global"], ["/global", "/global", "/"],
    [project, project, dashboard], [dashboard, dashboard, project], [SAVED, dashboard, project]]) {
  const doc = parse(route === SAVED ? fs.readFileSync(SAVED, "utf8") : await get(route));
  const header = doc.querySelector("header");
  assert.equal(header.querySelector('[data-piece="brand"]').getAttribute("href"), "/", route);
  assert.equal(header.querySelector('[data-piece="switcher"] a').getAttribute("href"), "/", route);
  const tabs = header.querySelectorAll('nav [data-tab]');
  assert.deepEqual(tabs.filter(a => a.getAttribute("aria-current") === "page").map(a => a.getAttribute("href")), [current], route);
  assert.ok(tabs.some(a => a.getAttribute("href") === other), route + " must link to " + other);
  assert.equal(!!header.querySelector("#saves-to"), route === project || route === "/global", route);
  if (current === dashboard) assert.ok(!tabs.some(a => a.getAttribute("href") === "/global"));
}
`

// test-dashboard-redesign.sh AC5: edits are possible during a run, saves aren't.
const editorLiveRun = `
const {q, click} = await open(project);
const toggle = 'button[data-stage-switch="qa"]';
assert.ok(q("#savebar").hidden);
click(toggle);
assert.equal(q(toggle).getAttribute("aria-pressed"), "false");
assert.equal(q('.edit[data-path="roles.qa"] input').checked, false);
assert.deepEqual(changes(), [{op:"set", key:"roles.qa", value:false}]);
assert.ok(!q("#savebar").hidden && q("#save").disabled && !q("#discard").disabled);
click(toggle);
assert.ok(q("#savebar").hidden);
assert.deepEqual(changes(), []);
`

const editorSaveTargets = `
for (const [to, key, file] of [["repo", "agents.effort", PROJECT], ["me", "projects.acme/widget.agents.effort", GLOBAL], ["all", "agents.effort", GLOBAL]]) {
  const {q, click, input, loads} = await open(project);
  input("#saves-to", to);
  const effort = '#advanced .edit[data-path="agents.effort"] input';
  input(effort, "high");
  assert.ok(!q("#savebar").hidden && !q("#save").disabled);
  assert.ok(q("#savebar-text").textContent.includes(file));
  assert.deepEqual(changes(), [{op:"set", key, value:"high"}]);
  input(effort, "");
  assert.ok(q("#savebar").hidden);
  const add = '.add[data-prefix="board.statuses."]';
  input(add + " .name", "todo");
  input(add + " .new", "Todo");
  click(add + " button");
  if (to === "repo") {
    assert.deepEqual(changes(), [{op:"set", key:"board.statuses.todo", value:"Todo"}]);
    click("#discard");
    assert.deepEqual(loads, ["reload"]);
    continue;
  }
  assert.ok(q("#savebar").hidden && q("#status").textContent);
  assert.deepEqual(changes(), []);
}
const {q, input, click} = await open(project);
input("#saves-to", "me");
// A reorder is always committed, even with the user-file target selected.
const table = q(".mc-stages-table");
const order = () => table.querySelectorAll("tr[data-stage]").map(row => row.dataset.stage);
const [first, second, ...rest] = order();
for (const listener of table.listeners.keydown) {
  listener({target: q("button[data-move-stage]"), key: "ArrowDown", preventDefault() {}});
}
assert.deepEqual(order(), [second, first, ...rest]);
assert.deepEqual(changes(), [{op:"set", key:"pipeline.stages", value:order()}]);
assert.ok(q("#savebar-text").textContent.includes(PROJECT));
click("#discard");
const events = await open(project);
events.input("#saves-to", "me");
events.click('[data-event="info"]');
events.click('[data-event="merged"]');
assert.deepEqual(changes(), [{op:"set", key:"projects.acme/widget.notifications.events", value:["blocked", "info"]}]);
const restored = await open(project);
for (const event of ["merged", "blocked", "info"]) {
  assert.equal(restored.q('[data-event="' + event + '"]').getAttribute("aria-pressed"), String(event !== "merged"));
}
const elsewhere = await open("/project/acme/gone");
assert.equal(elsewhere.q('[data-event="info"]').getAttribute("aria-pressed"), "false");
`

// test-settings-json.sh AC4: a form edit holds the raw editor until the server
// supplies the combined draft. Even a refused check must not let Format erase it.
const editorHeldDraft = `
const before = fs.readFileSync(GLOBAL, "utf8");
const form = await open("/global");
form.input('#advanced .edit[data-path="agents.effort"] input', "low");
const draft = [{op:"set", key:"agents.effort", value:"low"}];
const held = await open("/json?file=global");
const area = held.q("#raw-text");
assert.ok(area.readOnly);
held.click("#format");
assert.equal(area.value, area.defaultValue);
assert.deepEqual(changes(), draft);
await held.clock.advance(0);
// A real refusal, not a successful check with validation errors.
fs.renameSync(GLOBAL, GLOBAL + ".before");
fs.mkdirSync(GLOBAL);
try { await reply("/json/check", 422); }
finally { fs.rmdirSync(GLOBAL); fs.renameSync(GLOBAL + ".before", GLOBAL); }
assert.equal(area.readOnly, false);
assert.ok(held.q("#status").textContent);
assert.match(held.q("#checks").textContent, /^not checked\b/);
held.click("#format");
assert.deepEqual(changes(), draft);

const {q, click, input, clock, loads} = await open("/json?file=global");
await clock.advance(0);
await reply("/json/check");
const combined = JSON.parse(q("#raw-text").value);
assert.equal(combined.agents.effort, "low");
combined.agents.model = "opus";
input("#raw-text", JSON.stringify(combined));
click("#format");
assert.equal(q("#raw-text").value, JSON.stringify(combined, null, 2) + "\n");
await clock.advance(400);
click("#save");
await reply("/json/check"); // the outstanding check redraws while the save is pending
assert.ok(q("main").inert && q("#save").disabled && q("#discard").disabled);
click("#save");
assert.deepEqual(posts.map(p => p.route), ["/save"]);
fs.writeFileSync(GLOBAL, "{}");
await reply("/save", 409);
assert.deepEqual(json(GLOBAL), {});
assert.ok(!q("main").inert && !q("#save").disabled && !q("#discard").disabled);
assert.deepEqual(JSON.parse(changes()[0].text), combined);
assert.deepEqual(loads, []);
fs.writeFileSync(GLOBAL, before);
click("#save");
await reply("/save");
assert.deepEqual(json(GLOBAL), combined);
assert.deepEqual(changes(), []);
assert.deepEqual(loads, ["reload"]);
`

// test-settings-json.sh AC5: use the actual repo-only problem and its Move action.
const editorMove = `
const raw = await open("/json?file=global");
await raw.clock.advance(0);
await reply("/json/check");
const select = raw.q("#problems select");
assert.ok(select.options.some(o => o.value === "acme/gone"));
select.value = "acme/gone";
raw.click("#problems button");
await reply("/json/move");
assert.equal(json(GLOBAL).verify.qa_mode, "local");
assert.equal(json(OTHER).verify, undefined);
`

const editorClearMove = editorMove + `
const {q, click} = await open("/project/acme/gone");
const field = '#advanced .edit[data-path="verify.qa_mode"]';
assert.equal(q(field + " input").value, "local");
click(field + " .clear");
assert.equal(q(field + " input").value, "");
assert.deepEqual(changes(), [{op:"clear", key:"verify.qa_mode"}]);
assert.equal(q("#pending ul").children.length, 1);
assert.ok(q("#pending ul").textContent.includes("(removed)"));
`

const editorSaveMove = `
const form = await open(project);
form.input('#advanced .edit[data-path="base_branch"] input', "trunk");
` + editorMove + `
await raw.clock.advance(0);
await reply("/json/check");
await reply("/json/check");
const before = fs.readFileSync(OTHER, "utf8");
const original = json(PROJECT);
fs.writeFileSync(OTHER, "{}");
assert.ok(!raw.q("#save").disabled);
raw.click("#save");
await reply("/save", 409);
assert.deepEqual(json(PROJECT), original);
assert.deepEqual(json(OTHER), {});
assert.equal(json(GLOBAL).verify.qa_mode, "local");
fs.writeFileSync(OTHER, before);
raw.click("#save");
await reply("/save");
assert.equal(json(PROJECT).base_branch, "trunk");
assert.equal(json(OTHER).verify.qa_mode, "local");
assert.equal(json(GLOBAL).verify, undefined);
assert.deepEqual(changes(), []);
`

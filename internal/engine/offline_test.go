package engine

import (
	"bytes"
	"context"
	"net/http"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/events"
	"github.com/benmarte/talos/internal/leases"
)

// Only the agent runs out of process. Its two hosted actions (transition the
// issue and open a PR) reach the in-memory host through files in its private
// HOME. The reviewer has no such channel: it must return a bound judgment.
const offlineAgent = `set -eu
test "$TALOS_ISSUE" = 7
test -n "$TALOS_DISPATCH_ID"
cat > "$HOME/$TALOS_ROLE.prompt"
test -s "$HOME/$TALOS_ROLE.prompt"
echo "$TALOS_ROLE" >> "$HOME/stages"
case "$TALOS_ROLE" in
validator)
    test ! -e greeting.txt
    echo pipeline:confirmed > "$HOME/issue-7.label"
    echo 'CONFIRMED: greeting.txt is missing'
    ;;
developer)
    test -z "$TALOS_PR"
    git checkout -qb feat/issue-7-greeting
    echo hello > greeting.txt
    git add greeting.txt
    git commit -qm 'Add the requested greeting'
    git push -q origin HEAD:refs/heads/feat/issue-7-greeting HEAD:refs/pull/19/head
    git rev-parse HEAD > "$HOME/pr-19.head"
    echo 'PR_OPENED: https://github.com/example/project/pull/19'
    ;;
reviewer)
    test "$TALOS_PR" = 19
    test "$TALOS_RESULT_READONLY" = 1
    test -n "$TALOS_RESULT_CONTEXT"
    head=$TALOS_DISPATCH_SHA
    test "$head" = "$(cat "$HOME/pr-19.head")"
    test "$(git show "$head:greeting.txt")" = hello
    printf '{"version":1,"role":"reviewer","dispatch":"%s","head":"%s","verdict":"APPROVED","summary":"Greeting matches issue 7","evidence":["Coverage %s | behavior=greeting.txt:1 prints hello | callers=greeting.txt:1 plain text | boundary=greeting.txt:1 no input | edges=greeting.txt:1 newline terminated"]}\n' "$TALOS_DISPATCH_ID" "$head" "$head"
    ;;
*) exit 1 ;;
esac
`

func TestOfflineForegroundIssueToMerge(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	dir, env, git := processCheckout(t)
	home := filepath.Dir(dir)
	env = append(env, "TMPDIR="+home, "GH_TOKEN=offline-fixture", "TALOS_STAGE_RESULTS=1")
	engineFile(t, home, "agent", offlineAgent)
	engineFile(t, dir, "talos.pipeline.json", `{
		"base_branch":"main", "vcs":{"provider":"github-api","repo":"example/project"},
		"board":{"enabled":false}, "pr":{"draft":false}, "spend":{"comment":false},
		"pipeline":{"stages":["validator","developer","reviewer"]},
		"roles":{"pm":false,"qa":false,"docs":false,"security":false},
		"agents":{"runner":"custom","runner_cmd":"/bin/sh ~/agent"},
		"merge":{"method":"merge","required_checks":["greeting"]}
	}`)
	git("commit", "-qam", "Pin offline pipeline policy")
	origin := filepath.Join(home, "origin.git")
	git("init", "--bare", "-q", "--template=", "--initial-branch=main", origin)
	git("remote", "add", "origin", origin)
	git("push", "-qu", "origin", "main")
	host := &offlineGitHub{home: home, origin: origin, env: env, base: git("rev-parse", "HEAD")}
	previous := http.DefaultTransport
	http.DefaultTransport = host
	t.Cleanup(func() { http.DefaultTransport = previous })

	var out, diagnostics bytes.Buffer
	p := runProcess{since: time.Now(), opt: RunOptions{Issue: 7, MaxIterations: 4, Stdout: &out, Stderr: &diagnostics}}
	initial, reason := discoverRun(ctx, dir, env, p.warn)
	if reason != "" {
		t.Fatal(reason)
	}
	e, _, reason := p.seal(ctx, initial, dir, filepath.Join(dir, ".git", "talos"))
	if reason != "" {
		t.Fatalf("seal: %s: %s", reason, &diagnostics)
	}
	// A targeted run may not silently take an unassigned issue. The operator
	// must claim it explicitly and the provider must confirm ownership.
	if wait := runForeground(ctx, e, p.opt, nil); wait.Line != "stop action=wait reason=unassigned hint=claim:7" || wait.Exit != 0 || host.claimed || host.agentFile("stages") != "" {
		t.Fatalf("unassigned issue: %+v, claimed=%t, host=%v", wait, host.claimed, host.failure)
	}
	if claim := e.Claim(ctx, 7); claim.Outcome != leases.ClaimTaken || claim.Owner != "operator" || !host.claimed {
		t.Fatalf("claim: %+v, host=%v", claim, host.failure)
	}
	got := runForeground(ctx, e, p.opt, nil)
	if host.failure != nil {
		t.Fatalf("%v; stages=%q run=%+v\n%s\n%s", host.failure, host.agentFile("stages"), got, &out, &diagnostics)
	}
	if got.Exit != 0 || got.Line != "stop merged pr=19" || got.Issue != 7 || !host.closed || !host.deleted {
		t.Fatalf("run=%+v merge=%q closed=%t branch deleted=%t\n%s\n%s", got, host.merge, host.closed, host.deleted, &out, &diagnostics)
	}
	if tip := git("--git-dir="+origin, "rev-parse", "main"); tip != host.merge || git("--git-dir="+origin, "show", "main:greeting.txt") != "hello" {
		t.Fatalf("remote main=%s, want merged greeting at %s", tip, host.merge)
	}
	if branch, head := git("branch", "--show-current"), git("rev-parse", "HEAD"); branch != "main" || head != host.merge {
		t.Fatalf("checkout after merge: %s at %s, expected main at %s", branch, head, host.merge)
	}
	path, err := e.eventLogPath()
	if err != nil {
		t.Fatal(err)
	}
	rows, skipped, err := events.Read(path)
	if err != nil || skipped != 0 {
		t.Fatalf("event log: %v, skipped=%d", err, skipped)
	}
	var results []string
	for _, row := range rows {
		switch row.Kind() {
		case "validator", "developer", "reviewer":
			verdict, _ := row.Text("verdict")
			results = append(results, row.Kind()+":"+verdict)
			if row.Kind() == "reviewer" && row["input_sha"] != host.head {
				t.Fatalf("unbound reviewer result: %v", row)
			}
		case "stage_effect":
			if row.Role() != "orchestrator" || row["input_sha"] != host.head {
				t.Fatalf("unbound write receipt: %v", row)
			}
			stage, _ := row.Text("stage")
			state, _ := row.Text("state")
			results = append(results, stage+":"+state)
		case "merged":
			issue, _ := row.Int("issue")
			pr, _ := row.Int("pr")
			if issue != 7 || pr != 19 {
				t.Fatalf("wrong merge attribution: %v", row)
			}
			results = append(results, "merged")
		}
	}
	want := []string{"validator:CONFIRMED", "developer:PR_OPENED", "reviewer:started", "reviewer:applied", "reviewer:APPROVED", "merged"}
	if !slices.Equal(results, want) {
		t.Fatalf("recorded results %v, want %v", results, want)
	}
}

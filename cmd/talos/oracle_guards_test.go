package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The scripts and this package stop a stage that changes the settings which
// govern it, a spending limit for one. Each case is the edit that a made-up
// stage does, by hand (talos agents) and inside a driven run.

// guarded registers the checkout and gives it a limit in the user-level file,
// beside another project with a far higher one.
func (s *oracleSide) guarded(t *testing.T, edit string) {
	t.Helper()
	home := filepath.Join(s.root, "home", ".talos")
	put := func(name string, mode os.FileMode, v any) {
		data, err := json.Marshal(v)
		if err == nil {
			err = os.WriteFile(filepath.Join(home, name), data, mode)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	put("talos.pipeline.json", 0o600, object{"projects": object{
		oracleRepo:    object{"limits": object{"tokens_per_issue": 1000}},
		"other/thing": object{"limits": object{"tokens_per_issue": 999999}}}})
	put("maps/index.json", 0o600, object{oracleRepo: object{"root": s.dir, "file": "offline-widget.html"}})
	s.host.issue(8, "Fresh", "New.\n", "pipeline:ready")
	// Not in the checkout: a run refuses one that is not clean.
	s.program(t, "stage", "cat >/dev/null\nU="+home+"/talos.pipeline.json M="+home+"/maps/index.json\n"+edit+"\necho CONFIRMED")
	s.env = append(s.env, "TALOS_ISSUE=8", "TALOS_ISSUE_NUMBER=8")
}

func (s *oracleSide) limit(t *testing.T) string {
	t.Helper()
	if s.native {
		return strings.TrimSpace(s.run(t, "config", "get", "limits.tokens_per_issue").stdout)
	}
	return strings.TrimSpace(s.run(t, "config", "limits.tokens_per_issue").stdout)
}

func TestOracleGuards(t *testing.T) {
	const (
		rename = `sed 's#"offline/widget":#"other/thing":#' "$M" >"$M.new" && mv "$M.new" "$M"`
		raise  = `sed 's#1000}#999999}#' "$U" >"$U.new" && chmod 600 "$U.new" && mv "$U.new" "$U"`
		lose   = `echo '{}' >"$M"`
		other  = `sed 's#999999#5#' "$U" >"$U.new" && chmod 600 "$U.new" && mv "$U.new" "$U"`
		listed = `sed 's#}}$#},"zz/new":{"root":"/nowhere"}}#' "$M" >"$M.new" && mv "$M.new" "$M"`
	)
	for _, tc := range []struct {
		name, edit string
		agents     string // the exit status of the scripts' hand dispatch
		native     string // and of this package's, where it is stricter
		stops      bool   // whether a driven run stops on both sides
	}{
		{"registry repointed", rename, "78", "78", true},
		{"user file loosened", `chmod g+w "$U"`, "78", "78", true},
		{"user file removed", `rm "$U"`, "78", "78", true},
		// A run pinned the limit when it began, and goes on under that one.
		{"own limit raised", raise, "78", "78", false},
		{"another project edited", other, "0", "0", false},
		{"another project listed", listed, "0", "0", false},
		// By hand the scripts only print a note, though the limit is gone.
		{"registry entry lost", lose, "0", "78", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			policy := oraclePolicy(oracleDirect, object{"agents": object{"runner": "custom", "runner_cmd": "stage"}})
			seed := func(s *oracleSide, t *testing.T) { s.guarded(t, tc.edit) }
			pair := func(call string) (want, got oracleResult, own *oracleSide) {
				ref, own := newOracleSide(t, false, policy, seed), newOracleSide(t, true, policy, seed)
				if a, b := ref.limit(t), own.limit(t); a != "1000" || b != a {
					t.Fatalf("the limit to protect: %q and %q", a, b)
				}
				want, got = ref.run(t, strings.Fields(call)...), own.run(t, strings.Fields(call)...)
				t.Logf("%s: scripts %s %q, native %s %q\n%s---\n%s", call, want.exit, want.stdout, got.exit, got.stdout, want.stderr, got.stderr)
				return want, got, own
			}
			const line = "reason=config-mutated role="
			want, got, own := pair("agents developer do")
			if want.exit != tc.agents || got.exit != tc.native || strings.Contains(got.stderr, line+"developer") != (tc.native == "78") {
				t.Errorf("by hand: scripts exit %s, native exit %s, want %s and %s", want.exit, got.exit, tc.agents, tc.native)
			}
			if tc.native == "0" && own.limit(t) != "1000" {
				t.Error("the limit is gone, and nothing stopped the stage")
			}
			want, got, _ = pair("run --issue 8 --max-iterations 1")
			for side, r := range map[string]oracleResult{"scripts": want, "native": got} {
				if r.exit != "1" || strings.Contains(r.stdout, line+"validator") != tc.stops {
					t.Errorf("driven, %s: exit %s, %q", side, r.exit, r.stdout)
				}
			}
			if want.writes != got.writes {
				t.Errorf("driven: requests that write\n%s", oracleDiff(want.writes, got.writes))
			}
		})
	}
}

// The scripts give every runner_cmd to a shell. This package does that only for
// one that the user-level file holds too.
func TestOracleShell(t *testing.T) {
	const (
		shell = `cd . && stage | sed "s/^/$TALOS_TEST_WORD: /"; test -z "$TALOS_TEST_FAIL" || exit 3`
		task  = "do `touch pwned` $(touch pwned); touch pwned"
	)
	own := object{"agents": object{"runner_cmd": shell}}
	for _, tc := range []struct {
		name, project string
		user          object
		stage, fail   string
		want, native  string // exit status by hand: the scripts', this package's
	}{
		{name: "approved", project: shell, user: own, want: "0", native: "0"},
		{name: "approved for this repository", project: shell, user: object{"projects": object{oracleRepo: own}}, want: "0", native: "0"},
		{name: "approved, fails", project: shell, user: own, fail: "1", want: "3", native: "3"},
		{name: "the repository's alone", project: shell, user: object{}, want: "0", native: "1"},
		{name: "approved for another repository", project: shell, user: object{"projects": object{"other/thing": own}}, want: "0", native: "1"},
		{name: "approved in other words", project: shell + " ", user: own, want: "0", native: "1"},
		{name: "prompt as a script", project: `stage; eval "$(cat)"`, user: object{"agents": object{"runner_cmd": `stage; eval "$(cat)"`}}, native: "1"},
		// A stage may not approve what comes after it. The scripts have no
		// approval, so for them this edit changes no setting in effect.
		{name: "a stage approves", project: "stage", user: object{}, want: "0", native: "78",
			stage: `echo '{"agents":{"runner_cmd":"stage"}}' >"$HOME/.talos/talos.pipeline.json"`},
		// #1712: a profile nothing selects is unrelated, so it does not stop
		// the stage; it approves nothing either (config TestPlantedProfile...).
		{name: "a stage adds an unselected profile", project: "stage", user: object{}, want: "0", native: "0",
			stage: `echo '{"agents":{"profiles":{"p":{"runner_cmd":"x; y"}}}}' >"$HOME/.talos/talos.pipeline.json"`},
		{name: "a stage approves through a selected profile", project: "stage", user: object{}, want: "78", native: "78",
			stage: `echo '{"agents":{"fallback":["p"],"profiles":{"p":{"runner_cmd":"stage"}}}}' >"$HOME/.talos/talos.pipeline.json"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			policy := oraclePolicy(oracleDirect, object{"agents": object{"runner": "custom", "runner_cmd": tc.project}})
			seed := func(s *oracleSide, t *testing.T) {
				for name, v := range map[string]object{"talos.pipeline.json": tc.user,
					"maps/index.json": {oracleRepo: object{"root": s.dir, "file": "offline-widget.html"}}} {
					data, err := json.Marshal(v)
					if err == nil {
						err = os.WriteFile(filepath.Join(s.root, "home", ".talos", name), data, 0o600)
					}
					if err != nil {
						t.Fatal(err)
					}
				}
				s.host.issue(8, "Fresh", "New.\n", "pipeline:ready")
				s.program(t, "stage", "echo x >>"+s.root+"/ran\n"+tc.stage+"\ngrep -c 'touch pwned' || :\necho CONFIRMED")
				s.env = append(s.env, "TALOS_ISSUE=8", "TALOS_ISSUE_NUMBER=8", "TALOS_TEST_WORD=a;b", "TALOS_TEST_FAIL="+tc.fail)
			}
			ran := func(s *oracleSide) bool {
				if _, err := os.Stat(filepath.Join(s.dir, "pwned")); err == nil && s.native {
					t.Error("a shell read the prompt")
				}
				_, err := os.Stat(filepath.Join(s.root, "ran"))
				return err == nil
			}
			refused := tc.native == "1"
			native := newOracleSide(t, true, policy, seed)
			got := native.run(t, "agents", "developer", task)
			if got.exit != tc.native || ran(native) == refused {
				t.Errorf("by hand, native: exit %s, ran %v\n%s%s", got.exit, ran(native), got.stdout, got.stderr)
			}
			if refused && (!strings.Contains(got.stderr, "agents: runner-command-invalid\n") || strings.Contains(got.stderr, "sed") || strings.Contains(got.stderr, "$(")) {
				t.Errorf("by hand, native says %q", got.stderr)
			}
			if tc.want == "" {
				return
			}
			ref := newOracleSide(t, false, policy, seed)
			want := ref.run(t, "agents", "developer", task)
			if want.exit != tc.want || !ran(ref) || !refused && want.stdout != got.stdout {
				t.Errorf("by hand, scripts: exit %s\n%s%s\nnative says\n%s", want.exit, want.stdout, want.stderr, got.stdout)
			}
			if tc.name == "approved" && !strings.Contains(got.stdout, "a;b: CONFIRMED") {
				t.Errorf("by hand: %q", got.stdout)
			}
			if tc.stage != "" || tc.fail != "" {
				return
			}
			ref, native = newOracleSide(t, false, policy, seed), newOracleSide(t, true, policy, seed)
			want, got = ref.run(t, "run", "--issue", "8", "--max-iterations", "1"), native.run(t, "run", "--issue", "8", "--max-iterations", "1")
			t.Logf("driven: scripts %s %q\nnative %s %q\n%s", want.exit, want.stdout, got.exit, got.stdout, got.stderr)
			if ran(native) == refused || strings.Contains(got.stdout, "reason=runner-command-invalid") != refused {
				t.Errorf("driven, native: exit %s, ran %v\n%s%s", got.exit, ran(native), got.stdout, got.stderr)
			}
			if !refused && (want.exit != got.exit || want.writes != got.writes) {
				t.Errorf("driven: exit %s and %s\n%s", want.exit, got.exit, oracleDiff(want.writes, got.writes))
			}
		})
	}
}

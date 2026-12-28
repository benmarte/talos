package runner

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestCheckCommand(t *testing.T) {
	for text, words := range map[string]string{
		// What the release documents, and what operators write.
		`agent | tee log`:                        "",
		`cd sub && agent --model "$TALOS_MODEL"`: "",
		`a "$(b)" > f 2>&1; exit 75`:             "",
		"# note's here\nagent < f":               "",
		`if a; then b; else c "${X#y}"; fi`:      "",
		`x=$((1 + 2)); a "$x" | b`:               "",
		`a | sh -c 'read -r x; echo "$x"' "$1"`:  "",
		`a | grep '$(eval' && echo "it's $1"`:    "",
		"a <<EOF | b\n$X\nEOF":                   "",
		// A value would be read as commands.
		`a; eval "$(cat)"`:                      "eval",
		`a; eval $TALOS_MODEL`:                  "eval",
		"a; eval \"`cat`\"":                     "eval",
		`a | bash -c "$(cat)"`:                  "-c",
		`a; sh -lc "agent $TALOS_MODEL"`:        "-c",
		`a; "$SHELL" -c "$X"`:                   "-c",
		`a; /bin/sh -c $(cat)`:                  "-c",
		`a "$(sh -c "$X")"`:                     "-c",
		`(cd x; env A=1 zsh -c "${X:-$(cat)}")`: "-c",
		`a "${X:-$(eval "$Y")}" | b`:            "eval",
		"a `eval $X` | b":                       "eval",
		"a # eval $X\neval $X":                  "eval",
		`a > "$log" 2>&1 & xargs dash -c "$1"`:  "-c",
	} {
		repo := Connection{Runner: Custom, Command: text}
		if err := repo.CheckCommand(); !errors.Is(err, ErrShellSyntax) || !errors.Is(err, errNotOperator) || strings.Contains(err.Error(), text) {
			t.Errorf("%s: a repository's command: %v", text, err)
		}
		own := repo
		own.Operator = true
		err := own.CheckCommand()
		if words == "" && err != nil || words != "" && (!errors.Is(err, ErrShellSyntax) || !strings.Contains(err.Error(), words)) {
			t.Errorf("%s: the operator's command: %v", text, err)
		}
	}
	// Approval changes nothing for a plain command, or for a broken one.
	plain := Connection{Runner: Custom, Command: `agent $TALOS_MODEL`, Operator: true}
	call, err := plain.custom([]string{"TALOS_MODEL=a;b"}, "")
	if err != nil || !slices.Equal(call.argv, []string{"agent", "a;b"}) {
		t.Errorf("a plain command: %q, %v", call.argv, err)
	}
	inner := Connection{Runner: Custom, Command: `sh -c "agent $TALOS_MODEL"`, Operator: true}
	if _, err := inner.custom([]string{"TALOS_MODEL=a;b"}, ""); !errors.Is(err, ErrShellSyntax) {
		t.Errorf("a value reached a script: %v", err)
	}
	for _, text := range []string{"", `a "b`, "a | b\x00", "a | b " + strings.Repeat("x", maxArgument)} {
		if err := (Connection{Runner: Custom, Command: text, Operator: true}).CheckCommand(); err == nil {
			t.Errorf("%.20q was accepted", text)
		}
	}
	if err := (Connection{Runner: Codex, Command: "a | b"}).CheckCommand(); err != nil {
		t.Errorf("a runner that has no command: %v", err)
	}
}

func TestOperatorCommandRuns(t *testing.T) {
	const text = `printf '%s|' "$0" "$TALOS_MODEL"; cat | tr a-z A-Z`
	own := Connection{Runner: Custom, Command: text, Operator: true}
	call, err := own.custom(nil, "$(touch x)")
	if err != nil {
		t.Fatal(err)
	}
	// The shell gets the operator's words alone, and the prompt goes to stdin.
	if !slices.Equal(call.argv, []string{"/bin/sh", "-c", text}) || call.noStdin || len(call.env) != 0 {
		t.Fatalf("got %q, %q, %v", call.argv, call.env, call.noStdin)
	}
}

func TestOperatorApproval(t *testing.T) {
	const shell = `agent | tee log`
	project := `{"agents":{"runner":"custom","runner_cmd":"` + shell + `","fallback":["spare"],
		"roles":{"qa":{"runner_cmd":"other | shell"}},
		"profiles":{"spare":{"runner":"custom","runner_cmd":"` + shell + `"}}}}`
	for name, tc := range map[string]struct {
		global, project string
		want            bool
	}{
		"only the repository's": {``, project, false},
		"the operator's too":    {`{"agents":{"runner_cmd":"` + shell + `"}}`, project, true},
		"another text":          {`{"agents":{"runner_cmd":"` + shell + ` x"}}`, project, false},
		// #1712: a profile approves only when the operator's own layers select
		// it; one nothing selects, or only the repository, approves nothing.
		"in an unselected operator profile":  {`{"agents":{"profiles":{"mine":{"runner_cmd":"` + shell + `"}}}}`, project, false},
		"in a profile only the repo selects": {`{"agents":{"profiles":{"spare":{"runner_cmd":"` + shell + `"}}}}`, project, false},
		"in a profile the operator selects":  {`{"agents":{"fallback":["spare"],"profiles":{"spare":{"runner_cmd":"` + shell + `"}}}}`, project, true},
		"for this repository":                {`{"projects":{"o/r":{"agents":{"runner_cmd":"` + shell + `"}}}}`, `{"vcs":{"repo":"o/r"},` + project[1:], true},
		"for another repository":             {`{"projects":{"o/x":{"agents":{"runner_cmd":"` + shell + `"}}}}`, `{"vcs":{"repo":"o/r"},` + project[1:], false},
		"the repository's own claim":         {``, `{"projects":{"o/r":{"agents":{"runner_cmd":"` + shell + `"}}},"vcs":{"repo":"o/r"},` + project[1:], false},
		"only the operator's":                {`{"agents":{"runner":"custom","runner_cmd":"` + shell + `"}}`, `{}`, true},
	} {
		cfg, err := ResolveConfig(connectionConfig(t, tc.global, tc.project))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		primary, err := cfg.Primary("developer", false)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if primary.Command != shell || primary.Operator != tc.want || (primary.CheckCommand() == nil) != tc.want {
			t.Errorf("%s: %q operator=%v %v", name, primary.Command, primary.Operator, primary.CheckCommand())
		}
		chain, _ := cfg.Fallbacks("developer", primary)
		for _, next := range chain {
			if next.Command == shell && next.Operator != tc.want {
				t.Errorf("%s: fallback operator=%v", name, next.Operator)
			}
		}
		if tc.project != `{}` {
			if len(chain) != 1 {
				t.Errorf("%s: %d fallbacks", name, len(chain))
			}
			if qa, err := cfg.Primary("qa", false); err != nil || qa.Operator {
				t.Errorf("%s: another role's command: %+v, %v", name, qa, err)
			}
		}
	}
}

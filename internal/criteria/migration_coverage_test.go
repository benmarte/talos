package criteria

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// #714 AC64-65, AC75-77. A named older failure is tolerable only if the
// frozen run accounted for all the covered cases from the red version.
func TestMigrationFrozenCoverage(t *testing.T) {
	const (
		path     = "greet › Fleet › opens"
		open     = "  ✓ " + path + " (5ms)\n"
		closeRow = "  ✓ greet › Fleet › closes (5ms)\n"
		retry    = "  ✘ " + path + " (retry #1) (5ms)\n"
		attempts = "  ✘ " + path + " (5ms)\n" + retry
		vitest   = " ❯ src/fleet.test.ts (3 tests | 3 failed) 12ms\n   × Fleet > opens 4ms\n   × Fleet > closes 4ms\n   × Fleet > docks 4ms\n"
		whole    = " ✓ src/fleet.test.ts (3 tests) 412ms\n"
		slow     = "   ✓ Fleet > opens 310ms\n"
		older    = " ❯ src/old.test.ts (1 test | 1 failed) 3ms\n   × Old > reads legacy 3ms\n"
	)
	for _, c := range []struct {
		name, marker, red, head, frozen string
		unfinished                      bool
	}{
		{"only final segment in source", path, "", open, older, true},
		{"second result missing", path, open + open, open + open, open + older, true},
		{"retry is not owed", path, attempts, open, open + older, false},
		{"describe retry is not owed", "greet › Fleet", attempts + closeRow, open + closeRow, open + closeRow + older, false},
		{"retry alone cannot excuse crash", path, retry, open, older, true},
		{"passing file lists slow case", "Fleet", vitest, whole + slow, whole + slow + older, false},
		{"passing file lists no cases", "Fleet", vitest, whole + slow, whole + older, false},
		{"failing file stops early", "Fleet", vitest, whole + slow, " ❯ src/fleet.test.ts (4 tests | 1 failed) 12ms\n" + slow + "   × Old > reads legacy 3ms\n", true},
	} {
		run := frozenRun{
			table:  ParseCriteria([]byte("- [ ] AC1 greet (test)\n- [ ] AC2 fleet (covered: " + c.marker + ")\n")),
			red:    []byte(badGreet + c.red),
			head:   []byte(okGreet + c.head),
			frozen: []byte(okGreet + c.frozen),
			source: codeLines([]byte("name=opens\n")),
		}
		equal(t, c.name, run.unfinished(), c.unfinished)
	}
}

// #714 AC7 and AC10: neither unchanged tests nor a fallback overlay needs a
// third run. The overlay must judge the head test, not the original red test.
func TestMigrationNoFrozenReplay(t *testing.T) {
	for _, fallback := range []bool{false, true} {
		head, want := "check", ExitOK
		if fallback {
			head, want = "weak", ExitFail
		}
		r := newRepo(t, map[string]string{greet: "check"}, map[string]string{greet: head, "feature.txt": "hello"})
		if fallback {
			r.touched += "README.md\n"
		}
		e := r.engine(greetSpec, nil)
		runs := 0
		e.Run = func(ctx context.Context, cmd Command) (CommandResult, error) {
			if cmd.Kind == CommandTests {
				runs++
			}
			return r.run(ctx, cmd)
		}
		got := qa(e, "")
		equal(t, got.Stdout, got.ExitCode, want)
		equal(t, "red and head only", runs, 2)
		lacks(t, "no frozen evidence", got.Stdout, "frozen")
		if fallback {
			has(t, "fallback vacuity", got.Results, "AC1 FAIL vacuous (green at red@bbbbbbbb+tests)")
		}
	}
}

const migrationSpec = specHead + "- [ ] AC1 greet (test)\n- [ ] AC2 flag (test)\n"

// #747 AC5 and #773 AC2-4, AC6. Each file contains its result rows, so a
// single run can exercise several labels, including pre-existing ones.
func TestMigrationRedCheckScope(t *testing.T) {
	const (
		old   = "tests/test-old.sh"
		x     = "tests/test-x.sh"
		pass1 = "  ok  AC1 greet\n"
		fail1 = "FAIL  AC1 greet\n"
		pass2 = "  ok  AC2 flag\n"
		fail2 = "FAIL  AC2 flag\n"
		pass3 = "  ok  AC3 extra\n"
	)
	for _, c := range []struct {
		name      string
		base, red map[string]string
		mismatch  string
		collision bool
	}{
		{"unchanged older label", map[string]string{old: pass1}, map[string]string{old: pass1, greet: fail1 + pass2}, "AC2", false},
		{"new label in older file", map[string]string{old: pass1}, map[string]string{old: pass1 + pass3, greet: fail1 + fail2}, "AC3", false},
		{"two changed files", map[string]string{old: pass1, greet: pass1}, map[string]string{old: fail1, greet: fail1 + pass2}, "AC2", true},
		{"two new files", nil, map[string]string{old: fail1, greet: fail1 + pass2}, "AC2", true},
		{"changed and new labels", map[string]string{old: pass1, x: pass2}, map[string]string{old: pass1, x: fail2, greet: fail1}, "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRepo(t, c.red, c.red)
			for p, text := range c.base {
				r.commits[baseSHA][p] = text
			}
			r.hook = func(call string) *GitResult {
				for p, before := range c.base {
					if strings.HasPrefix(call, "diff ") && strings.HasSuffix(call, " -- "+p) {
						var diff string
						for _, row := range strings.Split(strings.TrimSuffix(c.red[p], "\n"), "\n") {
							if !strings.Contains(before, row) {
								diff += "+" + row + "\n"
							}
						}
						return &GitResult{Stdout: []byte(diff)}
					}
				}
				return nil
			}
			spec := migrationSpec
			if c.mismatch == "AC3" {
				spec += "- [ ] AC3 extra (test)\n"
			}
			files := []string{greet, old}
			if c.red[x] != "" {
				files = append(files, x)
			}
			e := r.engine(spec+"\n**Tests:** `"+strings.Join(files, "` `")+"`\n", nil)
			var ran []string
			e.Run = func(ctx context.Context, cmd Command) (CommandResult, error) {
				if cmd.Kind != CommandTests {
					return r.run(ctx, cmd)
				}
				var result CommandResult
				for i, arg := range cmd.Argv {
					if arg == "--for" {
						p := cmd.Argv[i+1]
						data, err := os.ReadFile(filepath.Join(cmd.Dir, p))
						if err != nil {
							t.Fatal(err)
						}
						ran = append(ran, p)
						result.Output = append(result.Output, data...)
						if strings.Contains(string(data), "FAIL") {
							result.ExitCode = 1
						}
					}
				}
				return result, nil
			}
			got := e.RedCheck(context.Background(), "7", "")
			slices.Sort(ran)
			equal(t, "files run", ran, files)
			want := ExitOK
			var mismatches []KindMismatch
			if c.mismatch != "" {
				want = ExitFail
				mismatches = []KindMismatch{{c.mismatch, KindSame}}
				has(t, "reported mismatch", got.Stdout, "kind-mismatch "+c.mismatch+" want=same")
			}
			equal(t, "mismatches", got.Mismatches, mismatches)
			if c.collision {
				want = ExitSpec
				equal(t, "collision", got.Collisions, []Collision{{"AC1", files}})
			}
			equal(t, got.Stdout, got.ExitCode, want)
		})
	}
}

// #773 AC10: a regression pass cannot supply a missing criterion result.
func TestMigrationRegressionIsNotEvidence(t *testing.T) {
	const old = "tests/test-old.sh"
	r := newRepo(t, map[string]string{greet: "check"}, map[string]string{greet: "check", old: "weak", "feature.txt": "hello"})
	e := r.engine(migrationSpec+testLine+"**Regression:** `"+old+"`\n", nil)
	var runs []string
	e.Run = func(ctx context.Context, cmd Command) (CommandResult, error) {
		if cmd.Kind == CommandTests && slices.Contains(cmd.Argv, old) {
			runs = append(runs, r.at[cmd.Dir])
			return CommandResult{Output: []byte("  ok  AC2 flag\n")}, nil
		}
		return r.run(ctx, cmd)
	}
	got := qa(e, "")
	equal(t, "regression only at head", runs, []string{headSHA})
	equal(t, got.Stdout, got.ExitCode, ExitFail)
	has(t, "missing evidence", got.Results, "AC2 FAIL head=missing red=missing")
}

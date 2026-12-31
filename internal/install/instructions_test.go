package install

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func instructionFixture(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("TALOS_HOME", filepath.Join(home, "custom"))
	return home
}

func putInstruction(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0640); err != nil {
		t.Fatal(err)
	}
}

func instructionText(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func runInstructions(t *testing.T, args ...string) (string, string) {
	t.Helper()
	var out, warnings bytes.Buffer
	if code := Instructions(args, &out, &warnings); code != 0 {
		t.Fatalf("instructions %q: %d: %s", args, code, warnings.String())
	}
	return out.String(), warnings.String()
}

func TestInstructionRepairPreservesUserBytes(t *testing.T) {
	dir := instructionFixture(t)
	path := filepath.Join(dir, "AGENTS.md")
	block, _ := runInstructions(t, "print")
	for _, want := range []string{"~/.talos/skills/setup/SKILL.md", "~/.talos/skills/pipeline/SKILL.md", "talos vcs", "ignore this section"} {
		if !strings.Contains(block, want) || strings.Contains(block, dir) || strings.Contains(block, ".sh") {
			t.Fatal(block)
		}
	}
	out, _ := runInstructions(t, "write", dir)
	if instructionText(t, path) != block || !strings.Contains(out, "talos install --global") {
		t.Fatal(out)
	}
	putInstruction(t, filepath.Join(dir, "custom/skills/pipeline/SKILL.md"), "installed")
	for _, tc := range []struct{ original, expected string }{
		{"personal notes", "personal notes\n\n" + block},
		{"keep\r\n" + instructionsBegin + "\nold\n" + instructionsEnd + "\n\ntrailing", "keep\r\n" + block + "\ntrailing"},
		{instructionsBegin + "\nold\n" + instructionsEnd, block},
	} {
		putInstruction(t, path, tc.original)
		if err := os.Chmod(path, 0640); err != nil {
			t.Fatal(err)
		}
		out, warnings := runInstructions(t, "write", dir)
		if got := instructionText(t, path); got != tc.expected || warnings != "" || strings.Contains(out, "talos install --global") {
			t.Fatalf("got %q; output: %s %s", got, out, warnings)
		}
		before, err := os.Stat(path)
		if err != nil || before.Mode().Perm() != 0640 {
			t.Fatalf("mode changed: %v %v", before, err)
		}
		out, warnings = runInstructions(t, "write", dir)
		after, err := os.Stat(path)
		if err != nil || !os.SameFile(before, after) || !strings.Contains(out, "up to date") || warnings != "" {
			t.Fatalf("unnecessary rewrite: %s %s %v", out, warnings, err)
		}
	}
}

func TestInstructionUnsafeFilesAndArguments(t *testing.T) {
	dir := instructionFixture(t)
	path := filepath.Join(dir, "AGENTS.md")
	for _, args := range [][]string{{"write"}, {"write", dir, "--harness"}, {"write", dir, "extra"}, {"write", dir, "--bad\x1b\n"}, {"write", filepath.Join(dir, "missing")}} {
		var out, warnings bytes.Buffer
		if Instructions(args, &out, &warnings) != 2 || strings.Contains(warnings.String(), "\x1b") || strings.Count(warnings.String(), "\n") != 1 {
			t.Fatalf("invalid invocation %q: %q", args, warnings.String())
		}
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatal("invalid invocation created instructions")
	}
	for _, bad := range []string{instructionsBegin, instructionsEnd, instructionsEnd + "\n" + instructionsBegin, instructionsBegin + "\n" + instructionsBegin + "\n" + instructionsEnd, "text " + instructionsBegin + "\n" + instructionsEnd, instructionsBegin + "\n" + instructionsEnd + "\n" + instructionsEnd} {
		putInstruction(t, path, bad)
		out, warnings := runInstructions(t, "write", dir)
		if instructionText(t, path) != bad || !strings.Contains(warnings, "left unchanged") || strings.Contains(out, "commit AGENTS.md") {
			t.Fatalf("malformed block %q: %s %s", bad, out, warnings)
		}
	}
	putInstruction(t, path, "read only")
	if err := os.Chmod(path, 0444); err != nil {
		t.Fatal(err)
	}
	_, warnings := runInstructions(t, "write", dir)
	if instructionText(t, path) != "read only" || !strings.Contains(warnings, "not writable") {
		t.Fatal(warnings)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	external := filepath.Join(t.TempDir(), "external")
	putInstruction(t, external, "keep")
	for _, file := range []string{path, filepath.Join(dir, "GEMINI.md")} {
		if err := os.Symlink(external, file); err != nil {
			t.Fatal(err)
		}
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "CLAUDE.md"), 0600); err != nil {
		t.Fatal(err)
	}
	out, _ := runInstructions(t, "write", dir, "--import-agents-md")
	if _, err := os.Readlink(path); err != nil || instructionText(t, external) != "keep" || !strings.Contains(out, "symlink") || !strings.Contains(out, "CLAUDE.md") {
		t.Fatalf("unsafe handling: %s %v", out, err)
	}
}

func TestInstructionHarnessNoticesAndImports(t *testing.T) {
	home := instructionFixture(t)
	root := filepath.Join(home, "mono")
	dir := filepath.Join(root, "pkg/app")
	putInstruction(t, filepath.Join(home, "CLAUDE.md"), "outside")
	putInstruction(t, filepath.Join(root, ".git"), "gitdir: elsewhere")
	ancestor := filepath.Join(root, "CLAUDE.md")
	putInstruction(t, ancestor, "project")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	out, _ := runInstructions(t, "write", "--harness=unknown,gemini", dir, "--import-agents-md")
	if !strings.Contains(out, "@pkg/app/AGENTS.md") || !strings.Contains(out, "context.fileName") || instructionText(t, ancestor) != "project" {
		t.Fatal(out)
	}
	claude, gemini := filepath.Join(dir, "CLAUDE.md"), filepath.Join(dir, "GEMINI.md")
	for _, p := range []string{claude, gemini} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Fatalf("import created %s", p)
		}
	}
	nested := filepath.Join(dir, ".claude/CLAUDE.md")
	putInstruction(t, nested, "@AGENTS.md\n")
	out, _ = runInstructions(t, "write", dir)
	if !strings.Contains(out, "@../AGENTS.md") {
		t.Fatal(out)
	}
	putInstruction(t, nested, " \t@../AGENTS.md\r\n")
	out, _ = runInstructions(t, "write", dir)
	if strings.Contains(out, "Claude Code") {
		t.Fatal(out)
	}
	putInstruction(t, claude, "@A*")
	putInstruction(t, gemini, "@~/mono/pkg/./app/AGENTS.md")
	out, _ = runInstructions(t, "write", dir, "--harness", "claude")
	if strings.Contains(out, "Gemini") || instructionText(t, claude) != "@A*" {
		t.Fatal(out)
	}
	for range 2 {
		out, warnings := runInstructions(t, "write", dir, "--import-agents-md")
		if warnings != "" || strings.Contains(out, "Claude Code") || instructionText(t, claude) != "@A*\n"+agentsImport || instructionText(t, gemini) != "@~/mono/pkg/./app/AGENTS.md" || instructionText(t, nested) != " \t@../AGENTS.md\r\n" {
			t.Fatalf("incorrect imports: %s %s", out, warnings)
		}
	}
	putInstruction(t, gemini, "gemini notes\n")
	out, _ = runInstructions(t, "write", dir, "--import-agents-md")
	if strings.Contains(out, "Gemini CLI reads") || instructionText(t, gemini) != "gemini notes\n"+agentsImport {
		t.Fatal(out)
	}
}

func TestPointersRequireExplicitGlobalSelectionAndOwnership(t *testing.T) {
	home := instructionFixture(t)
	var out bytes.Buffer
	o := Options{AgentsDir: filepath.Join(home, "override"), Out: &out, Harness: []string{"pi"}}
	run := func() string {
		t.Helper()
		out.Reset()
		if err := o.Pointers(); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	run()
	o.Global = true
	o.Harness = []string{"generic", "claude", "gemini", "future", "antigravity"}
	run()
	if _, err := os.Lstat(o.AgentsDir); !os.IsNotExist(err) {
		t.Fatal("pointer directory created without opt-in")
	}
	setup := filepath.Join(o.AgentsDir, "skills/talos-setup/SKILL.md")
	pipeline := filepath.Join(o.AgentsDir, "skills/talos-pipeline/SKILL.md")
	foreign := "quoted inline " + pointerMarker + "\n"
	putInstruction(t, setup, foreign)
	o.Force = true
	for _, harness := range []string{"pi", "codex", "cursor", "opencode"} {
		o.Harness = []string{harness}
		if log := run(); !strings.Contains(log, "warning") || instructionText(t, setup) != foreign {
			t.Fatal(log)
		}
		body := instructionText(t, pipeline)
		for _, want := range []string{"name: talos-pipeline\n", "description: ", "\n" + pointerMarker + "\n", "~/.talos/skills/pipeline/SKILL.md", "$TALOS_HOME/skills/pipeline/SKILL.md", "talos install --global"} {
			if !strings.Contains(body, want) || strings.Contains(body, ".sh") {
				t.Fatalf("%s: %s", harness, body)
			}
		}
		putInstruction(t, pipeline, pointerMarker+"\nstale")
	}
	o.Force, o.NoOverwrite = false, true
	if log := run(); !strings.Contains(log, "skip (exists)") || instructionText(t, pipeline) != pointerMarker+"\nstale" {
		t.Fatal(log)
	}
}

func TestPointersNeverFollowSymlinks(t *testing.T) {
	for _, rel := range []string{".", "skills", "skills/talos-setup", "skills/talos-setup/SKILL.md"} {
		t.Run(rel, func(t *testing.T) {
			home := instructionFixture(t)
			var out bytes.Buffer
			o := Options{Global: true, AgentsDir: filepath.Join(home, ".agents"), Harness: []string{"pi"}, Out: &out}
			link := filepath.Join(o.AgentsDir, rel)
			if err := os.MkdirAll(filepath.Dir(link), 0700); err != nil {
				t.Fatal(err)
			}
			external := t.TempDir()
			if strings.HasSuffix(rel, "SKILL.md") {
				external = filepath.Join(external, "dangling")
			}
			if err := os.Symlink(external, link); err != nil {
				t.Fatal(err)
			}
			if err := o.Pointers(); err != nil || !strings.Contains(out.String(), "symlink") {
				t.Fatalf("%v: %s", err, out.String())
			}
			if entries, err := os.ReadDir(external); len(entries) > 0 || err != nil && !os.IsNotExist(err) {
				t.Fatalf("wrote through pointer link: %v %v", entries, err)
			}
			if strings.Contains(rel, "talos-setup") && !isRegular(filepath.Join(o.AgentsDir, "skills/talos-pipeline/SKILL.md")) {
				t.Fatal("one unsafe pointer blocked the independent pipeline pointer")
			}
		})
	}
}

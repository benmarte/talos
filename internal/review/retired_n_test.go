package review

import "testing"

// retiredWaived is the approval check's answer for a one-file change: the
// file keeps the approval only if it is not protected and a waiver covers it.
func retiredWaived(p waiverPolicy, file string) bool {
	return !p.protected(file) && p.waives(file)
}

// test-vcs-shared-approval-sha.sh (#428): agent instructions are never waived,
// casefolded and at any depth, while documentation, near-miss prefixes and
// docs/agents/ are; a config waiver cannot widen the instruction paths.
func TestRetiredN_AgentInstructionsAreNeverWaived(t *testing.T) {
	policy := waiverPolicy{entries: defaultWaivers, guides: map[string]bool{"review.md": true, "verify.md": true}}
	for _, file := range []string{
		"agents/qa.md", "skills/pipeline/SKILL.md", "templates/prompts/qa.md", "AGENTS.md", "CLAUDE.md",
		"sub/AGENTS.md", "a/b/CLAUDE.md",
		".claude/agents/developer.md", ".claude/skills/x/SKILL.md", ".claude/commands/pr.md", ".claude/talos/scripts/x.sh", ".agents/x.md",
		"Skills/pipeline/SKILL.md", "Agents/qa.md", "Templates/Prompts/qa.md", "AGENTS.MD", "Claude.md", "claude.md", "sub/agents.md", ".Claude/agents/x.md",
		"GEMINI.md", "sub/GEMINI.md", ".gemini/system.md", ".agent/rules/x.md", ".pi/SYSTEM.md", "AGENTS.override.md", "a/b/AGENTS.override.md",
		".codex/config.toml", ".codex/notes.md", ".claude/rules/x.md", "CLAUDE.local.md", "sub/CLAUDE.local.md",
		"GEMINI.MD", "Gemini.md", ".Gemini/x.md", ".PI/x.md", "AGENTS.OVERRIDE.MD", "claude.LOCAL.md", ".Claude/Rules/x.md",
		"sub/.claude/rules/x.md", "sub/.agents/rules/x.md", "sub/.agent/rules/x.md", "sub/.gemini/system.md", "sub/.pi/SYSTEM.md", "sub/.codex/notes.md",
		"a/b/.claude/skills/x/SKILL.md", "a/.claude/agents/x.md", "a/.Claude/Commands/x.md", "a/.AGENTS/x.md",
		"skills/\u00fc/SKILL.md", "Skills/\u00fc/x.md",
	} {
		if retiredWaived(policy, file) {
			t.Errorf("%s was waived under the default waiver", file)
		}
	}
	for _, file := range []string{
		"README.md", "docs/reference.md", "CHANGELOG.md", "templates/comments/qa-verdict.md", "agentsx/note.md", ".claude/notes.md", "Docs/guide.md",
		"docs/agents/x.md", "docs/skills/x.md", "docs/gemini-notes.md", ".pip/x.md", ".agentx/x.md", ".gemini-notes/x.md", ".codexx/x.md",
		"GEMINI.md.example", "sub/.pip/x.md", "sub/.agentx/x.md", "sub/.claude/notes.md",
		"docs/\u00fc.md", "docs/a\tb.md", "docs/a\nb.md",
	} {
		if !retiredWaived(policy, file) {
			t.Errorf("%s was not waived under the default waiver", file)
		}
	}
	for _, entries := range [][]string{{"*.md"}, {"*.md*"}} {
		wide := waiverPolicy{entries: entries, guides: policy.guides}
		for _, file := range []string{"GEMINI.md", ".pi/SYSTEM.md", "sub/.claude/rules/x.md", "sub/.agents/rules/x.md", "skills/\u00fc/SKILL.md", "Skills/\u00fc/x.md"} {
			if retiredWaived(wide, file) {
				t.Errorf("the waiver %q waived %s", entries, file)
			}
		}
	}
	if !policy.protected(".gemini/**") {
		t.Error("a waiver entry under .gemini/ is not reported as an instruction path")
	}
}

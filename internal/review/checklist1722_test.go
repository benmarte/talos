package review

import (
	"reflect"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

const riskSpec1722 = "**PM spec:** synthetic\n" +
	"- [ ] AC1 The title shows in the list\n" +
	"- [ ] AC2 Title is at most 10 characters and 12 bytes in storage\n" +
	"- [x] AC3 A retry after a state change keeps the saved draft\n"

// AC31: criteria that name a limit or a retry come first, each item has an ID
// bound to its text, and the changed paths add caller/failure-path items.
func TestRiskChecklistDerivedFromCriteria1722(t *testing.T) {
	items := RiskChecklist(riskSpec1722, []string{"lib/save.go"})
	var rules []string
	for _, it := range items {
		rules = append(rules, it.Rule)
	}
	want := []string{
		"AC2 Title is at most 10 characters and 12 bytes in storage",
		"AC3 A retry after a state change keeps the saved draft",
		"AC1 The title shows in the list",
		"Callers and failure paths of lib/save.go",
	}
	if !reflect.DeepEqual(rules, want) {
		t.Fatalf("rules %q", rules)
	}
	if !strings.HasPrefix(items[0].ID, "R1-") || !strings.HasPrefix(items[3].ID, "R4-") {
		t.Errorf("ids %+v", items)
	}
	if RiskLines(nil) != "" || len(RiskChecklist("**PM spec:** no criteria here", nil)) != 0 {
		t.Error("a spec without criteria produced a checklist")
	}
}

// AC31 limits: the count, the per-rule characters and bytes and the total bytes
// are bounded, cut on a rune boundary, where characters and bytes differ.
func TestRiskChecklistBoundsCharactersAndBytes1722(t *testing.T) {
	cjk := strings.Repeat("限", 100) // 100 characters, 300 bytes
	acute := strings.Repeat("é", 200)
	items := RiskChecklist("- [ ] "+cjk+"\n- [ ] "+acute+"\n- [ ] "+strings.Repeat("a", 500), nil)
	if len(items) != 3 {
		t.Fatalf("%+v", items)
	}
	for i, it := range items {
		chars, size := utf8.RuneCountInString(it.Rule), len(it.Rule)
		if !utf8.ValidString(it.Rule) || chars > RiskItemMaxChars || size > RiskItemMaxBytes {
			t.Errorf("item %d: %d chars, %d bytes, valid %v", i, chars, size, utf8.ValidString(it.Rule))
		}
		t.Logf("item %d: %d chars, %d bytes", i, chars, size)
	}
	// 100 CJK characters are within the character limit but 300 bytes break
	// the byte limit: the cut is 80 whole characters.
	if got := utf8.RuneCountInString(items[0].Rule); got != 80 || len(items[0].Rule) != 240 {
		t.Errorf("cjk rule is %d chars, %d bytes", got, len(items[0].Rule))
	}
	// 200 two-byte characters pass the character cut at 160 (320 bytes), then
	// the byte cut keeps 120 whole characters.
	if got := utf8.RuneCountInString(items[1].Rule); got != 120 || len(items[1].Rule) != 240 {
		t.Errorf("acute rule is %d chars, %d bytes", got, len(items[1].Rule))
	}
	if got := utf8.RuneCountInString(items[2].Rule); got != RiskItemMaxChars || len(items[2].Rule) != RiskItemMaxChars {
		t.Errorf("ascii rule is %d chars, %d bytes", got, len(items[2].Rule))
	}

	var many strings.Builder
	for i := 0; i < 12; i++ {
		many.WriteString("- [ ] AC" + string(rune('A'+i)) + " " + strings.Repeat("限", 80) + "\n")
	}
	items = RiskChecklist(many.String(), nil)
	total := 0
	for _, it := range items {
		total += len(it.Rule)
	}
	if len(items) > RiskMaxItems || total > RiskBlockMaxBytes {
		t.Errorf("%d items, %d bytes", len(items), total)
	}
	t.Logf("12 criteria of 240 bytes: %d items, %d bytes", len(items), total)
}

// The documented bound is the whole rendered block: header, item prefixes and
// rules, with many long multi-byte criteria on offer.
func TestRiskLinesWholeBlockBounded1722(t *testing.T) {
	var spec strings.Builder
	for i := 0; i < 20; i++ {
		spec.WriteString("- [ ] AC" + strings.Repeat("9", i+1) + " limit " + strings.Repeat("限", 100) + "\n")
	}
	var paths []string
	for i := 0; i < 20; i++ {
		paths = append(paths, strings.Repeat("é", 150)+"/f.go")
	}
	for name, changed := range map[string][]string{"spec only": nil, "with paths": paths} {
		block := RiskLines(RiskChecklist(spec.String(), changed))
		if block == "" || len(block) > RiskBlockMaxBytes {
			t.Errorf("%s: block is %d bytes, bound %d", name, len(block), RiskBlockMaxBytes)
		}
		t.Logf("%s: block %d bytes of %d", name, len(block), RiskBlockMaxBytes)
	}
}

// Unicode format characters (bidi overrides, zero-width marks) cannot hide in
// or reorder a rule.
func TestRiskChecklistDropsFormatCharacters1722(t *testing.T) {
	items := RiskChecklist("- [ ] AC1 max\u202e 10\u200b by\u2066tes\ufeff\n", []string{"a\u202eb.go"})
	if len(items) != 2 || items[0].Rule != "AC1 max 10 bytes" || items[1].Rule != "Callers and failure paths of ab.go" {
		t.Fatalf("%+v", items)
	}
	for _, r := range RiskLines(items) {
		if unicode.Is(unicode.Cf, r) {
			t.Errorf("format character %U in the block", r)
		}
	}
}

// The spec is data: control characters, backticks and line breaks cannot turn a
// criterion into a second line or a command.
func TestRiskChecklistIsPlainData1722(t *testing.T) {
	items := RiskChecklist("- [ ] limit `rm -rf /`\x07 end\r\n- [ ] AC9\tmax\x1b[31m red", nil)
	for _, it := range items {
		if strings.ContainsAny(it.Rule, "`\n\r\x07\x1b\t") {
			t.Errorf("%q", it.Rule)
		}
	}
	if len(items) != 2 || items[0].Rule != "limit rm -rf / end" {
		t.Errorf("%+v", items)
	}
}

// AC31 handoff: each listed rule needs a test line or a gap line with a reason.
// A retry that crosses a state change (the spec's limit is reworded) leaves the
// changed rule unanswered by the earlier evidence while unchanged rules keep it.
func TestRiskHandoffNeedsEvidenceAcrossStateChange1722(t *testing.T) {
	items := RiskChecklist(riskSpec1722, nil)
	id := func(it RiskItem) string { return it.ID }
	testing1 := "Testing\n" +
		"- " + id(items[0]) + " test: TestTitleBytes\n" +
		id(items[1]) + " gap: no retry harness yet\n" +
		id(items[2]) + " test:\n"
	if got := RiskUnanswered(items, testing1); !reflect.DeepEqual(got, []string{items[2].ID}) {
		t.Fatalf("round one: unanswered %v", got)
	}
	if got := RiskUnanswered(items, "all risks covered"); len(got) != 3 {
		t.Errorf("free text answered: %v", got)
	}
	if got := RiskUnanswered(items, id(items[0])+" gap:   \n"); len(got) != 3 {
		t.Errorf("a gap with no reason answered: %v", got)
	}

	// The retry: the spec's byte limit changed from 12 to 8 between attempts.
	changed := strings.Replace(riskSpec1722, "12 bytes", "8 bytes", 1)
	again := RiskChecklist(changed, nil)
	if again[0].Rule == items[0].Rule || again[0].ID == items[0].ID {
		t.Fatalf("a changed rule kept its id: %+v / %+v", items[0], again[0])
	}
	testing1 += id(items[2]) + " test: TestDraftRetry\n"
	if got := RiskUnanswered(items, testing1); len(got) != 0 {
		t.Fatalf("round one with every line: %v", got)
	}
	if got := RiskUnanswered(again, testing1); !reflect.DeepEqual(got, []string{again[0].ID}) {
		t.Errorf("after the state change: unanswered %v, want only %s", got, again[0].ID)
	}
}

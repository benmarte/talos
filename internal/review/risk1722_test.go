package review

import (
	"reflect"
	"testing"
)

func risk1722Config(extra map[string]any) map[string]any {
	c := map[string]any{
		"roles.independent_risk": true, "roles.adversarial": true, "pipeline.consolidate_roles": true,
		"pipeline.risk_areas": []any{"Billing"},
		"roles.required_when": map[string]any{"security": []any{"auth/**", "**/Secrets.yml", "cfg/*.env"}, "adversarial": []any{"core/**"}},
	}
	for k, v := range extra {
		c[k] = v
	}
	return c
}

func risk1722Input(files ...string) RoleInput {
	return RoleInput{
		Active: []string{"reviewer", "security", "adversarial"}, Head: shaA, Files: changes(files...), FilesRead: true,
		Detail:  PullDetail{Head: shaA, ChangedFiles: len(files), Title: "Tidy", Labels: []string{"security:approved"}, LabelsRead: true},
		History: func() (bool, error) { return false, nil },
	}
}

// A required_when match keeps the matching specialist; glob rules are
// case-insensitive, `*` crosses `/`, `**/` is zero or more directories.
func TestRiskMatchKeepsSpecialists1722(t *testing.T) {
	for _, c := range []struct {
		name    string
		files   []string
		keep    string
		skip    string
		matched int
	}{
		{"case-insensitive", []string{"AUTH/Login.go"}, "security", "adversarial", 1},
		{"star crosses slash", []string{"cfg/a/b/prod.env"}, "security", "adversarial", 1},
		{"double star, zero dirs", []string{"secrets.yml"}, "security", "adversarial", 1},
		{"double star, many dirs", []string{"a/b/c/SECRETS.YML"}, "security", "adversarial", 1},
		{"other specialist", []string{"core/x.go", "docs/a.md"}, "adversarial", "security", 1},
	} {
		d := DecideRoles(lookup(risk1722Config(nil)), false, risk1722Input(c.files...))
		if !contains(d.Roles, c.keep) || contains(d.Skipped, c.keep) || !contains(d.Roles, "reviewer") {
			t.Errorf("%s: %+v", c.name, d)
		}
		if !reflect.DeepEqual(d.Skipped, []string{c.skip}) || d.MatchedCount != c.matched {
			t.Errorf("%s: skipped %v matched %d", c.name, d.Skipped, d.MatchedCount)
		}
	}
	d := DecideRoles(lookup(risk1722Config(nil)), false, risk1722Input("docs/a.md"))
	same(t, "no match", []any{d.Roles, d.Skipped, d.Reason}, []any{[]string{"reviewer"}, []string{"security", "adversarial"}, "no-match"})
}

// Consolidation (a waiver) never applies to a risk-matched, unclassified or
// unreadable file set.
func TestConsolidationNeverOnRiskUnclassifiedUnreadable1722(t *testing.T) {
	every := []string{"reviewer", "security", "adversarial"}
	cases := map[string]RoleInput{}
	in := risk1722Input("lib/a.go")
	in.Detail.Title = "Fix BILLING totals"
	cases["title risk area"] = in
	cases["path risk area"] = risk1722Input("lib/billing/a.go")
	cases["migration path"] = risk1722Input("db/Migrations/1.sql")
	in = risk1722Input("lib/a.go")
	in.Detail.Labels = []string{"billing-v2"}
	cases["label risk area"] = in
	in = risk1722Input("lib/a.go")
	in.Detail.LabelsRead = false
	cases["labels unread"] = in
	in = risk1722Input("lib/a.go")
	in.FilesRead = false
	cases["files unreadable"] = in
	in = risk1722Input("lib/a.go")
	in.Detail.ChangedFiles = 5
	cases["truncated list"] = in
	in = risk1722Input("lib/new.go")
	in.Files = []ChangedFile{{Filename: "lib/new.go", Status: "renamed", Previous: "auth/old.go", HasPrevious: true}}
	cases["renamed out of a risk area"] = in
	in = risk1722Input("lib/a.go")
	in.Files = []ChangedFile{{Filename: "lib/a.go", Status: "weird"}}
	cases["unknown status"] = in
	for name, in := range cases {
		d := DecideRoles(lookup(risk1722Config(nil)), false, in)
		if len(d.Skipped) != 0 || !reflect.DeepEqual(d.Roles, every) || d.Reason == "no-match" || d.Reason == "partial" {
			t.Errorf("%s: %+v", name, d)
		}
	}
}

// config-invalid, files-unreadable and unsupported-provider fail closed to every
// enabled role, with the reason named and nothing skipped.
func TestRiskFailClosed1722(t *testing.T) {
	every := []string{"reviewer", "security", "adversarial"}
	for _, c := range []struct {
		name, reason string
		config       map[string]any
		mutate       func(*RoleInput)
	}{
		{"unsupported provider", "unsupported-provider", risk1722Config(map[string]any{"vcs.provider": "gitlab"}), nil},
		{"azure", "unsupported-provider", risk1722Config(map[string]any{"vcs.provider": "azure"}), nil},
		{"unknown role in rule", "config-invalid", risk1722Config(map[string]any{"roles.required_when": map[string]any{"qa": []any{"a/**"}}}), nil},
		{"empty glob list", "config-invalid", risk1722Config(map[string]any{"roles.required_when": map[string]any{"security": []any{}}}), nil},
		{"non-map rule", "config-invalid", risk1722Config(map[string]any{"roles.required_when": []any{"auth/**"}}), nil},
		{"glob that climbs", "config-invalid", risk1722Config(map[string]any{"roles.required_when": map[string]any{"security": []any{"../x"}}}), nil},
		{"non-bool independent_risk", "config-invalid", risk1722Config(map[string]any{"roles.independent_risk": "yes"}), nil},
		{"no usable risk areas", "config-invalid", risk1722Config(map[string]any{"pipeline.risk_areas": []any{"none"}}), nil},
		{"reviewer disabled", "config-invalid", risk1722Config(nil), func(in *RoleInput) { in.Active = []string{"security", "adversarial"} }},
		{"read failed", "files-unreadable", risk1722Config(nil), func(in *RoleInput) { in.FilesRead = false }},
		{"empty file list", "files-unreadable", risk1722Config(nil), func(in *RoleInput) { in.Files, in.Detail.ChangedFiles = nil, 0 }},
		{"3000 files", "files-unreadable", risk1722Config(nil), func(in *RoleInput) {
			in.Files = make([]ChangedFile, 3000)
			for i := range in.Files {
				in.Files[i] = ChangedFile{Filename: "lib/a.go", Status: "modified"}
			}
			in.Detail.ChangedFiles = 3000
		}},
		{"no head", "files-unreadable", risk1722Config(nil), func(in *RoleInput) { in.Head = "nothex" }},
	} {
		in := risk1722Input("lib/a.go")
		if c.mutate != nil {
			c.mutate(&in)
		}
		d := DecideRoles(lookup(c.config), false, in)
		want := every
		if c.name == "reviewer disabled" {
			want = in.Active
		}
		if d.Reason != c.reason || len(d.Skipped) != 0 || !reflect.DeepEqual(d.Roles, want) {
			t.Errorf("%s: %+v", c.name, d)
		}
	}
}

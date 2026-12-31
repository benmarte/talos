package glvcs

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRetiredQ_GitLabLabelData(t *testing.T) {
	for verb, kind := range map[string]string{"label-issue": "issues", "label-pr": "merge_requests"} {
		l := newLab(t)
		l.json("PUT "+proj+"/"+kind+"/5", `{"iid":5}`)
		const label = "-it's $(touch sentinel) x"
		check(t, l.adapter(), 0, "", verb, "5", "--add", label, "--remove", "a b")
		var payload map[string]string
		if w := l.writes(); len(w) != 1 || json.Unmarshal([]byte(w[0].body), &payload) != nil || payload["add_labels"] != label || payload["remove_labels"] != "a b" {
			t.Errorf("%s: %v", verb, w)
		}
	}
}

func TestRetiredQ_GitLabAssignmentWarnings(t *testing.T) {
	for _, name := range []string{"unresolved", "rejected", "unverified"} {
		t.Run(name, func(t *testing.T) {
			l := newLab(t)
			l.json("GET "+proj+"/issues/42", `{"iid":42,"assignees":[]}`)
			if name == "unresolved" {
				l.on("GET user", answer(403, `{}`))
			} else {
				l.json("GET user", `{"username":"operator1"}`)
				l.json("GET users", `[{"id":77,"username":"operator1"}]`)
				if name == "rejected" {
					l.on("PUT "+proj+"/issues/42", answer(403, `{}`))
				} else {
					l.json("PUT "+proj+"/issues/42", `{"iid":42}`)
				}
			}
			a := l.adapter("TALOS_CFG_ISSUES_ASSIGNEE=self")
			check(t, a, 0, "", "assign-issue", "42")
			if notes := strings.Join(a.TakeNotices(), "\n"); !strings.Contains(notes, "WARNING") || strings.Contains(notes, "assigned to operator1") {
				t.Errorf("unverified assignment: %s", notes)
			}
			if writes := l.writes(); name == "unresolved" && len(writes) != 0 || name != "unresolved" && len(writes) != 1 {
				t.Errorf("assignment requests: %v", writes)
			}
		})
	}
}

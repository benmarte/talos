package events

import "strconv"

// HandoffHistory folds prior proof and failures for the driver and for the
// standalone handoffs hook. A failed head needs every failed gate to pass.
func HandoffHistory(rows []Event, repo string) handoffIndex {
	index := handoffIndex{}
	for _, row := range rows {
		if row["repo"] != nil && row["repo"] != "" && row["repo"] != repo {
			continue
		}
		issue, ok := row.Key("issue")
		if !ok {
			continue
		}
		h := index[issue]
		h.observe(row)
		if h.head != "" || h.causes != nil {
			index[issue] = h
		} else {
			delete(index, issue)
		}
	}
	return index
}

type handoffIndex map[string]handoffHistory

func (index handoffIndex) Excludes(issue, pr int, head string) bool {
	h, ok := index[strconv.Itoa(issue)]
	return ok && (h.failed == head || h.pr == int64(pr) && h.head == head)
}

type handoffHistory struct {
	pr     int64
	head   string
	failed string
	causes map[string]bool
}

func (h *handoffHistory) observe(row Event) {
	kind := row.Kind()
	verdict, _ := row.Text("verdict")
	head, _ := row.Text("sha")
	if kind == "engineering_handoff" {
		pr, _ := row.Int("pr")
		*h = handoffHistory{pr: pr, head: head}
		return
	}
	fail, pass := false, false
	switch kind {
	case "stage_start":
		fail = row["stage"] == "developer"
	case "queue_eject":
		fail = true
	case "qa":
		fail, pass = verdict == "FAIL", verdict == "PASS"
	case "reviewer":
		fail, pass = verdict == "CHANGES", verdict == "APPROVED"
	case "adversarial", "security":
		fail, pass = verdict == "FINDINGS", verdict == "CLEAR"
	case "docs":
		pass = row["verdict"] == nil
	default:
		return
	}
	if kind != "stage_start" && kind != "queue_eject" {
		fail = (fail || verdict == "RESTAMP_FAIL") && row["reason"] != "ci-pending"
		pass = pass || verdict == "RESTAMP_PASS"
	}
	if pass {
		delete(h.causes, kind)
		if len(h.causes) == 0 {
			h.failed = ""
		}
	}
	if !fail {
		return
	}
	if head == "" {
		head, _ = row.Text("input_sha")
	}
	if head == "" {
		head = h.failed
	}
	if head == "" {
		head = h.head
	}
	if h.causes == nil || head != h.failed {
		h.causes = map[string]bool{}
	}
	if kind != "stage_start" || len(h.causes) == 0 {
		h.causes[kind] = true
	}
	h.failed, h.head, h.pr = head, "", 0
}

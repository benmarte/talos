package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const offlineBranch = "feat/issue-7-greeting"

type offlineObject = map[string]any

// Reads may be concurrent. Missing resources, out-of-order writes and duplicate
// effects fail the test even when the caller treats the endpoint as optional.
type offlineGitHub struct {
	mu                sync.Mutex
	failure           error
	home, origin      string
	env               []string
	base, head        string
	merge, diff       string
	issueNotes        []offlineObject
	prNotes           []offlineObject
	claimed           bool
	approved          bool
	parallel, secured bool
	changeSpec        bool
	retryQA, qaPassed bool
	prBlocked         bool
	issueBlocked      bool
	checked           bool
	headRead          bool
	issueRead         bool
	deleted           bool
	closed            bool
}

func (h *offlineGitHub) RoundTrip(r *http.Request) (*http.Response, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if r.Body != nil {
		defer r.Body.Close()
	}
	status, answer := h.serve(r)
	if status == 0 || h.failure != nil {
		if h.failure == nil {
			h.failure = fmt.Errorf("unexpected or out-of-order GitHub request: %s %s", r.Method, r.URL.RequestURI())
		}
		status, answer = http.StatusBadRequest, offlineObject{"message": "request refused"}
	}
	var data []byte
	if diff, ok := answer.(string); ok {
		data = []byte(diff)
	} else if status != http.StatusNoContent {
		var err error
		data, err = json.Marshal(answer)
		if err != nil {
			return nil, err
		}
	}
	return &http.Response{StatusCode: status, Header: make(http.Header), Request: r, Body: io.NopCloser(bytes.NewReader(data))}, nil
}

func (h *offlineGitHub) git(ctx context.Context, args ...string) string {
	if h.failure != nil {
		return ""
	}
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir, cmd.Env = h.origin, h.env
	out, err := cmd.CombinedOutput()
	if err != nil {
		h.failure = fmt.Errorf("origin git %v: %w: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (h *offlineGitHub) agentFile(name string) string {
	data, err := os.ReadFile(filepath.Join(h.home, name))
	if err != nil && !os.IsNotExist(err) {
		h.failure = err
	}
	return strings.TrimSpace(string(data))
}

func (h *offlineGitHub) issue() offlineObject {
	label := "pipeline:ready"
	if h.agentFile("issue-7.label") == "pipeline:confirmed" {
		label = "pipeline:confirmed"
	}
	labels := []offlineObject{{"name": label}}
	if h.issueBlocked {
		labels = append(labels, offlineObject{"name": "pipeline:blocked"})
	}
	assignees := []offlineObject{}
	if h.claimed {
		assignees = append(assignees, offlineObject{"login": "operator"})
	}
	state := "open"
	if h.closed {
		state = "closed"
	}
	spec := "Add the greeting.\n\n**Acceptance criteria:**\n- [ ] AC1 greeting.txt contains the single line hello (prose: wording of the greeting)\n"
	if h.changeSpec && h.agentFile("stages") == "validator\ndeveloper\nreviewer\nsecurity" {
		spec = strings.Replace(spec, "hello", "welcome", 1)
	}
	return offlineObject{"number": 7, "state": state, "title": "Add a greeting", "user": offlineObject{"login": "author"},
		"body":   spec,
		"labels": labels, "assignees": assignees,
		"html_url": "https://github.com/example/project/issues/7"}
}

func (h *offlineGitHub) pull() offlineObject {
	repo := offlineObject{"full_name": "example/project"}
	labels := []offlineObject{}
	if h.approved {
		labels = append(labels, offlineObject{"name": "review:approved"})
	}
	if h.prBlocked {
		labels = append(labels, offlineObject{"name": "pipeline:blocked"})
	}
	if h.qaPassed {
		labels = append(labels, offlineObject{"name": "qa:pass"})
	}
	if h.secured {
		labels = append(labels, offlineObject{"name": "security:approved"})
	}
	pr := offlineObject{"number": 19, "title": "Add greeting", "body": "Closes #7", "user": offlineObject{"login": "operator"},
		"state": "open", "mergeable": true, "mergeable_state": "clean", "auto_merge": nil, "draft": false, "labels": labels, "changed_files": 1,
		"head": offlineObject{"ref": offlineBranch, "sha": h.head, "repo": repo},
		"base": offlineObject{"ref": "main", "sha": h.base, "repo": repo}, "html_url": "https://github.com/example/project/pull/19"}
	if h.merge != "" {
		pr["state"], pr["merged"], pr["merge_commit_sha"] = "closed", true, h.merge
		pr["merged_at"] = time.Now().UTC().Format(time.RFC3339)
	}
	return pr
}

func (h *offlineGitHub) attemptCount() int {
	if h.retryQA {
		return 1
	}
	return 0
}

func (h *offlineGitHub) serve(r *http.Request) (int, any) {
	if h.failure != nil || r.URL.Scheme != "https" || r.URL.Host != "api.github.com" || r.Header.Get("Authorization") != "Bearer offline-fixture" {
		return 0, nil
	}
	user := offlineObject{"login": "operator"}
	if r.Method == "GET" && r.URL.Path == "/user" {
		return 200, user
	}
	if r.Method == "GET" && r.URL.Path == "/repos/example/project" {
		return 200, offlineObject{"full_name": "example/project", "allow_auto_merge": true}
	}
	path, ok := strings.CutPrefix(r.URL.Path, "/repos/example/project/")
	if !ok {
		return 0, nil
	}
	ctx := r.Context()
	var body struct {
		Labels, Assignees []string
		Body, State, SHA  string
		Method            string `json:"merge_method"`
	}
	if r.Body != nil && json.NewDecoder(r.Body).Decode(&body) != nil {
		return 0, nil
	}
	switch r.Method + " " + path {
	case "GET issues/7":
		if h.headRead && h.merge == "" {
			h.issueRead = true
		}
		return 200, h.issue()
	case "GET issues":
		if h.closed || r.URL.Query().Get("labels") != "" {
			return 200, []offlineObject{}
		}
		return 200, []offlineObject{h.issue()}
	case "POST issues/7/assignees":
		if !h.claimed && slices.Equal(body.Assignees, []string{"operator"}) && h.agentFile("stages") == "" {
			h.claimed = true
			return 201, h.issue()
		}
	case "GET issues/7/comments":
		return 200, append([]offlineObject{}, h.issueNotes...)
	case "GET pulls":
		if h.head == "" && h.agentFile("pr-19.head") != "" {
			h.head = h.git(ctx, "rev-parse", "refs/pull/19/head")
			if !h.claimed || h.head == h.base || h.head != h.agentFile("pr-19.head") || h.head != h.git(ctx, "rev-parse", "refs/heads/"+offlineBranch) {
				return 0, nil
			}
			h.diff = h.git(ctx, "diff", h.base, h.head)
		}
		state := r.URL.Query().Get("state")
		if h.head != "" && (state == "all" || state == h.pull()["state"]) {
			return 200, []offlineObject{h.pull()}
		}
		return 200, []offlineObject{}
	case "GET pulls/19":
		if h.head == "" {
			return 0, nil
		}
		if strings.Contains(r.Header.Get("Accept"), ".diff") {
			return 200, h.diff + "\n"
		}
		if h.checked && h.merge == "" {
			h.headRead = true
		}
		return 200, h.pull()
	case "GET pulls/19/files":
		return 200, []offlineObject{{"filename": "greeting.txt", "status": "added", "additions": 1, "deletions": 0, "changes": 1, "patch": "@@ -0,0 +1 @@\n+hello"}}
	case "GET issues/19/comments":
		return 200, append([]offlineObject{}, h.prNotes...)
	case "POST issues/19/comments", "POST issues/7/comments":
		note := offlineObject{"id": 100 + len(h.issueNotes) + len(h.prNotes), "user": user, "body": body.Body,
			"created_at": time.Now().UTC().Format(time.RFC3339), "html_url": "https://github.com/example/project/" + path}
		switch {
		case path == "issues/7/comments" && h.retryQA && h.prBlocked && h.issueBlocked && len(h.issueNotes) == 0 &&
			strings.Contains(body.Body, "<!-- talos:attempt stage=qa count=1 total=1 key=qa-"+h.head+" -->"):
			h.issueNotes = append(h.issueNotes, note)
		case path == "issues/7/comments" && h.merge != "" && len(h.issueNotes) == h.attemptCount() && strings.Contains(body.Body, "<!-- talos:issue-closed pr=19 -->"):
			h.issueNotes = append(h.issueNotes, note)
		case path == "issues/19/comments" && h.head != "" && len(h.prNotes) == 0 && strings.Contains(body.Body, "<!-- talos:spec -->"):
			h.prNotes = append(h.prNotes, note)
		case path == "issues/19/comments" && h.retryQA && h.approved && len(h.prNotes) == 2 &&
			h.agentFile("stages") == "validator\ndeveloper\nreviewer\nqa" &&
			strings.Contains(body.Body, "**QA:** FAIL — FAIL: environment: lane cleanup busy") &&
			strings.Contains(body.Body, "<!-- talos:qa-verdict sha="+h.head+" digest="):
			h.prNotes = append(h.prNotes, note)
		case path == "issues/19/comments" && h.retryQA && len(h.prNotes) == 3 && len(h.issueNotes) == 1 && !h.issueBlocked && !h.prBlocked &&
			h.agentFile("stages") == "validator\ndeveloper\nreviewer\nqa\nqa" &&
			strings.Contains(body.Body, "<!-- talos:approval sha="+h.head+" role=qa -->"):
			h.prNotes = append(h.prNotes, note)
		case path == "issues/19/comments" && h.parallel && h.approved && len(h.prNotes) == 2 && strings.Contains(body.Body, "<!-- talos:approval sha="+h.head+" role=security -->") && strings.Contains(body.Body, "Coverage "+h.head+" |"):
			h.prNotes = append(h.prNotes, note)
		case path == "issues/19/comments" && len(h.prNotes) == 1 && strings.Contains(body.Body, "<!-- talos:approval sha="+h.head+" role=reviewer -->") && strings.Contains(body.Body, "Coverage "+h.head+" |"):
			if h.parallel && h.agentFile("stages") != "validator\ndeveloper\nreviewer\nsecurity" {
				return 0, nil
			}
			h.prNotes = append(h.prNotes, note)
		default:
			return 0, nil
		}
		return 201, note
	case "POST issues/7/labels":
		if h.retryQA && len(h.prNotes) == 3 && !h.issueBlocked && slices.Equal(body.Labels, []string{"pipeline:blocked"}) {
			h.issueBlocked = true
			return 200, h.issue()["labels"]
		}
	case "DELETE issues/19/labels/pipeline:review", "DELETE issues/19/labels/qa:pass":
		if h.retryQA && !h.qaPassed && len(h.prNotes) == 3 {
			return 404, offlineObject{"message": "Label does not exist"}
		}
	case "DELETE issues/7/labels/pipeline:blocked":
		if h.qaPassed && !h.issueBlocked {
			return 404, offlineObject{"message": "Label does not exist"}
		}
		if h.issueBlocked && len(h.issueNotes) == 1 && len(h.prNotes) == 3 {
			h.issueBlocked = false
			return 200, h.issue()["labels"]
		}
	case "DELETE issues/19/labels/pipeline:blocked":
		if h.qaPassed && !h.prBlocked {
			return 404, offlineObject{"message": "Label does not exist"}
		}
		if h.prBlocked && len(h.issueNotes) == 1 && len(h.prNotes) == 3 {
			h.prBlocked = false
			return 200, h.pull()["labels"]
		}
	case "POST issues/19/labels":
		if h.retryQA && len(h.prNotes) == 3 && !h.prBlocked && slices.Equal(body.Labels, []string{"pipeline:blocked"}) {
			h.prBlocked = true
			return 200, h.pull()["labels"]
		}
		if h.retryQA && len(h.prNotes) == 4 && !h.qaPassed && slices.Equal(body.Labels, []string{"qa:pass"}) {
			h.qaPassed = true
			return 200, h.pull()["labels"]
		}
		if h.parallel && h.approved && !h.secured && len(h.prNotes) == 3 && slices.Equal(body.Labels, []string{"security:approved"}) {
			h.secured = true
			return 200, h.pull()["labels"]
		}
		if !h.approved && len(h.prNotes) == 2 && slices.Equal(body.Labels, []string{"review:approved"}) {
			h.approved = true
			return 200, h.pull()["labels"]
		}
		h.failure = fmt.Errorf("unexpected labels %v after %d PR notes, already approved=%t", body.Labels, len(h.prNotes), h.approved)
	case "GET commits/" + h.head + "/check-runs":
		if h.approved && (!h.retryQA || h.qaPassed && !h.prBlocked && !h.issueBlocked) {
			h.checked = true
		}
		return 200, offlineObject{"total_count": 1, "check_runs": []offlineObject{{"id": 15, "name": "greeting", "head_sha": h.head, "status": "completed", "conclusion": "success"}}}
	case "GET commits/" + h.head + "/status":
		return 200, offlineObject{"sha": h.head, "total_count": 0, "statuses": []offlineObject{}}
	case "PUT pulls/19/merge":
		// Require a fresh PR and issue snapshot after CI on the approved head.
		wantStages := "validator\ndeveloper\nreviewer"
		if h.parallel {
			wantStages += "\nsecurity"
		}
		if h.retryQA {
			wantStages += "\nqa\nqa"
		}
		if h.merge != "" || !h.issueRead || body.Method != "merge" || body.SHA != h.head || h.head == "" || h.parallel && !h.secured ||
			h.agentFile("stages") != wantStages || h.git(ctx, "rev-parse", "refs/heads/"+offlineBranch) != body.SHA {
			return 0, nil
		}
		h.merge = h.git(ctx, "commit-tree", h.head+"^{tree}", "-p", h.base, "-p", h.head, "-m", "Merge pull request #19")
		h.git(ctx, "update-ref", "refs/heads/main", h.merge, h.base)
		return 200, offlineObject{"merged": true, "sha": h.merge}
	case "DELETE git/refs/heads/" + offlineBranch:
		if h.merge != "" && !h.deleted {
			h.git(ctx, "update-ref", "-d", "refs/heads/"+offlineBranch, h.head)
			h.deleted = true
			return 204, nil
		}
	case "PATCH issues/7":
		if h.merge != "" && len(h.issueNotes) == h.attemptCount()+1 && !h.closed && body.State == "closed" {
			h.closed = true
			return 200, h.issue()
		}
	}
	return 0, nil
}

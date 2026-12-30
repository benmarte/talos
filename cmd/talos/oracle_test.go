package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/release029"
)

// These tests run a command twice: with the unmodified v0.29.0 scripts and with
// this package. Both sides start from the same made-up GitHub project, and what
// they print, what they ask the host to change and what they leave in the
// checkout must be the same.
//
// Nothing here can reach a network. The scripts' curl and the native HTTP
// transport are both this test binary, and it only knows how to dial one Unix
// socket in the test's own directory. The origin is a bare repository in that
// directory, git may use no protocol but file, and its wrapper refuses any
// other remote.

const oracleSocket = "TALOS_ORACLE_SOCKET"

func TestMain(m *testing.M) {
	if socket := os.Getenv(oracleSocket); socket != "" {
		http.DefaultTransport = &http.Transport{Proxy: nil, DisableKeepAlives: true,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return new(net.Dialer).DialContext(ctx, "unix", socket)
			},
		}
		http.DefaultTransport = oraclePlain{http.DefaultTransport}
		if len(os.Args) > 1 && os.Args[1] == "-oracle-curl" {
			os.Exit(oracleCurl(os.Args[2:], os.Stdin, os.Stdout, os.Stderr))
		}
		main()
	}
	// The driver starts its own program again to watch it, without the settings
	// of its caller. That process is the command too, never this test suite, and
	// it has no business on any network.
	if len(os.Args) > 1 && !strings.HasPrefix(os.Args[1], "-") {
		http.DefaultTransport = oracleOffline{}
		main()
	}
	os.Exit(m.Run())
}

type oracleOffline struct{}

func (oracleOffline) RoundTrip(r *http.Request) (*http.Response, error) {
	return nil, errors.New("no network in tests")
}

// oraclePlain hands an https request to the socket as it is, without TLS. The
// host it was meant for stays in the request, and the made-up one checks it.
type oraclePlain struct{ next http.RoundTripper }

func (p oraclePlain) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("X-Oracle-Origin", r.URL.Scheme+"://"+r.URL.Host)
	r.URL.Scheme = "http"
	return p.next.RoundTrip(r)
}

// oracleCurl is the part of curl that the scripts use.
func oracleCurl(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fail := func(err error) int {
		fmt.Fprintln(stderr, "curl: (7)", err)
		return 7
	}
	method, target, headerFile, format, out := "GET", "", "", "", ""
	header := make(http.Header)
	var body []byte
	add := func(line string) {
		k, v, _ := strings.Cut(line, ":")
		header.Add(strings.TrimSpace(k), strings.TrimSpace(v))
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		next := func() string {
			i++
			if i >= len(args) {
				return ""
			}
			return args[i]
		}
		switch arg {
		case "-sS", "-s", "-S", "-q", "-g", "-f", "-L":
		case "-X":
			method = next()
		case "-H":
			add(next())
		case "-D":
			headerFile = next()
		case "-w":
			format = next()
		case "-o":
			out = next()
		case "--max-time", "--connect-timeout":
			next()
		case "--data-binary", "-d":
			var err error
			if name, ok := strings.CutPrefix(next(), "@"); ok {
				body, err = os.ReadFile(name)
			} else {
				body = []byte(args[i])
			}
			if err != nil {
				return fail(err)
			}
		case "-K":
			next()
			config, err := io.ReadAll(stdin)
			if err != nil {
				return fail(err)
			}
			for line := range strings.Lines(string(config)) {
				key, value, _ := strings.Cut(strings.TrimSpace(line), " = ")
				value = strings.NewReplacer(`\"`, `"`, `\\`, `\`).Replace(strings.TrimSuffix(strings.TrimPrefix(value, `"`), `"`))
				switch key {
				case "header":
					add(value)
				case "url":
					target = value
				}
			}
		default:
			if strings.HasPrefix(arg, "-") {
				return fail(fmt.Errorf("oracle: unknown option %s", arg))
			}
			target = arg
		}
	}
	r, err := http.NewRequest(method, target, bytes.NewReader(body))
	if err != nil {
		return fail(err)
	}
	r.Header = header
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	answer, err := client.Do(r)
	if err != nil {
		return fail(err)
	}
	defer answer.Body.Close()
	data, err := io.ReadAll(answer.Body)
	if err != nil {
		return fail(err)
	}
	if headerFile != "" {
		var text bytes.Buffer
		fmt.Fprintf(&text, "HTTP/1.1 %s\r\n", answer.Status)
		answer.Header.Write(&text)
		text.WriteString("\r\n")
		if err := os.WriteFile(headerFile, text.Bytes(), 0o600); err != nil {
			return fail(err)
		}
	}
	if out != "" {
		if err := os.WriteFile(out, data, 0o600); err != nil {
			return fail(err)
		}
	} else {
		stdout.Write(data)
	}
	io.WriteString(stdout, strings.NewReplacer(`\n`, "\n", "%{http_code}", strconv.Itoa(answer.StatusCode)).Replace(format))
	return 0
}

type object = map[string]any

const (
	oracleRepo  = "offline/widget"
	oracleToken = "oracle-fixture-token"
	oracleOwner = "operator"
	oracleEpoch = 1796644800 // TALOS_NOW, and the host's clock at the start
)

// oracleHost is one repository on a made-up GitHub, with the REST answers the
// two sides read. It writes only to its own bare repository.
type oracleHost struct {
	mu      sync.Mutex
	git     func(args ...string) string // in the bare origin
	issues  map[int]object              // pull requests as well
	heads   map[int]string              // the branch of each pull request
	notes   map[int][]object
	red     func(sha string) bool // whether the check of a commit failed
	seq     int
	writes  []string
	unknown []string

	base   string                                      // the default branch, main when empty
	before func(r *http.Request, in []byte) (int, any) // the answers one test puts first, 0 for none
	more   func(r *http.Request) (int, any)            // the further answers of one test, 0 for none

	noAuto bool           // whether the repository refuses auto-merge
	states map[int]string // the mergeable_state of a pull request, clean when missing
}

func (h *oracleHost) trunk() string {
	if h.base == "" {
		return "main"
	}
	return h.base
}

func (h *oracleHost) now() string {
	h.seq++
	return time.Unix(oracleEpoch+int64(h.seq), 0).UTC().Format(time.RFC3339)
}

func (h *oracleHost) issue(n int, title, body string, labels ...string) {
	h.issues[n] = object{"number": n, "id": 1000 + n, "node_id": fmt.Sprint("I_", n), "title": title, "body": body, "state": "open",
		"user": object{"login": oracleOwner, "type": "User"}, "labels": oracleLabels(labels), "assignees": []object{{"login": oracleOwner}},
		"created_at": "2026-12-01T00:00:00Z", "updated_at": "2026-12-01T00:00:00Z", "comments": 0,
		"html_url": fmt.Sprintf("https://github.com/%s/issues/%d", oracleRepo, n)}
}

func (h *oracleHost) pull(n int, branch, title, body string, labels ...string) {
	h.issue(n, title, body, labels...)
	h.issues[n]["html_url"] = fmt.Sprintf("https://github.com/%s/pull/%d", oracleRepo, n)
	h.issues[n]["node_id"] = fmt.Sprint("PR_", n)
	h.heads[n] = branch
}

func (h *oracleHost) note(n int, author, body string) object {
	id := 5000 + h.seq + 1
	when := h.now()
	note := object{"id": id, "node_id": fmt.Sprint("IC_", id), "user": object{"login": author, "type": "User"}, "body": body, "created_at": when, "updated_at": when,
		"author_association": "OWNER", "html_url": fmt.Sprintf("https://github.com/%s/issues/%d#issuecomment-%d", oracleRepo, n, id)}
	h.notes[n] = append(h.notes[n], note)
	return note
}

func oracleLabels(names []string) []object {
	labels := make([]object, 0, len(names))
	for _, name := range names {
		labels = append(labels, object{"name": name})
	}
	return labels
}

func (h *oracleHost) labels(n int) []string {
	var names []string
	for _, l := range h.issues[n]["labels"].([]object) {
		names = append(names, l["name"].(string))
	}
	return names
}

func (h *oracleHost) tip(branch string) string {
	return h.git("rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
}

func (h *oracleHost) view(n int) object {
	pr := maps.Clone(h.issues[n])
	branch := h.heads[n]
	sha := h.tip(branch)
	if merged, ok := pr["merged_head"].(string); ok {
		sha = merged
	}
	delete(pr, "merged_head")
	repo := object{"full_name": oracleRepo, "id": 1, "default_branch": h.trunk(), "owner": object{"login": "offline"}, "name": "widget"}
	pr["head"] = object{"ref": branch, "sha": sha, "repo": repo, "label": "offline:" + branch, "user": object{"login": "offline"}}
	pr["base"] = object{"ref": h.trunk(), "sha": h.tip(h.trunk()), "repo": repo, "label": "offline:" + h.trunk()}
	if ref, ok := pr["base_ref"].(string); ok {
		pr["base"].(object)["ref"] = ref
		delete(pr, "base_ref")
	}
	pr["draft"] = pr["draft"] == true
	pr["mergeable"], pr["mergeable_state"] = true, "clean"
	if state := h.states[n]; state != "" {
		pr["mergeable_state"] = state
	}
	if _, ok := pr["auto_merge"]; !ok {
		pr["auto_merge"] = nil
	}
	if pr["merged_at"] == nil {
		pr["merged"], pr["merged_at"], pr["merge_commit_sha"] = false, nil, nil
	}
	return pr
}

// seen lets the host's goroutines see what the test set, and the test what they
// did: a process in between gives no such order.
func (h *oracleHost) seen() {
	h.mu.Lock()
	defer h.mu.Unlock()
}

func (h *oracleHost) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	status, answer := 0, any(nil)
	if h.before != nil {
		status, answer = h.before(r, body)
	}
	if status == 0 {
		status, answer = h.serve(r, body)
	}
	if status == 0 && h.more != nil {
		status, answer = h.more(r)
	}
	if status == 0 {
		h.unknown = append(h.unknown, r.Method+" "+r.URL.RequestURI())
		status, answer = 404, object{"message": "Not Found"}
	}
	if r.Method != "GET" {
		var sent any
		if json.Unmarshal(body, &sent) == nil { // the same document, however it is spaced
			body, _ = json.Marshal(sent)
		}
		h.writes = append(h.writes, fmt.Sprintf("%s %s %s = %d", r.Method, r.URL.RequestURI(), body, status))
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-RateLimit-Remaining", "4999")
	w.WriteHeader(status)
	if text, ok := answer.(string); ok {
		io.WriteString(w, text)
	} else if status != 204 {
		json.NewEncoder(w).Encode(answer)
	}
}

func (h *oracleHost) serve(r *http.Request, data []byte) (int, any) {
	if r.Header.Get("X-Oracle-Origin") != "https://api.github.com" || r.Header.Get("Authorization") != "Bearer "+oracleToken {
		return 0, nil
	}
	switch r.URL.Path {
	case "/user":
		return 200, object{"login": oracleOwner, "type": "User"}
	case "/rate_limit":
		pool := object{"limit": 5000, "remaining": 4999, "reset": oracleEpoch + 3600}
		return 200, object{"resources": object{"core": pool, "graphql": pool}}
	case "/repos/" + oracleRepo:
		return 200, object{"full_name": oracleRepo, "default_branch": h.trunk(), "allow_squash_merge": true, "allow_auto_merge": !h.noAuto, "permissions": object{"admin": true, "push": true}}
	}
	if r.Method == "POST" && r.URL.Path == "/graphql" {
		return h.graphql(data)
	}
	path, ok := strings.CutPrefix(r.URL.Path, "/repos/"+oracleRepo+"/")
	if !ok {
		return 0, nil
	}
	parts := strings.Split(path, "/")
	query := r.URL.Query()
	var in object
	_ = json.Unmarshal(data, &in)
	n := 0
	if len(parts) > 1 {
		n, _ = strconv.Atoi(parts[1])
	}
	known := h.issues[n] != nil
	numbers := slices.Sorted(maps.Keys(h.issues))
	slices.Reverse(numbers)
	switch {
	case r.Method == "POST" && path == "issues":
		n = 201
		for h.issues[n] != nil {
			n++
		}
		var names []string
		labels, _ := in["labels"].([]any)
		for _, label := range labels {
			names = append(names, label.(string))
		}
		title, _ := in["title"].(string)
		body, _ := in["body"].(string)
		h.issue(n, title, body, names...)
		return 201, h.issues[n]
	case r.Method == "GET" && path == "issues":
		list := []object{}
		for _, n := range numbers {
			row := maps.Clone(h.issues[n])
			if _, ok := h.heads[n]; ok {
				row["pull_request"] = object{"url": fmt.Sprintf("https://api.github.com/repos/%s/pulls/%d", oracleRepo, n)}
			}
			want := query.Get("labels")
			if state := query.Get("state"); state != "all" && state != "" && row["state"] != state || want != "" && !slices.Contains(h.labels(n), want) {
				continue
			}
			list = append(list, row)
		}
		return h.page(query, list)
	case r.Method == "GET" && path == "pulls":
		list := []object{}
		for _, n := range numbers {
			if _, ok := h.heads[n]; !ok {
				continue
			}
			row := h.view(n)
			if state := query.Get("state"); state != "all" && row["state"] != state && !(state == "" && row["state"] == "open") {
				continue
			}
			if head := query.Get("head"); head != "" && head != "offline:"+h.heads[n] {
				continue
			}
			list = append(list, row)
		}
		return h.page(query, list)
	case parts[0] == "issues" && known && len(parts) == 2:
		if r.Method == "PATCH" {
			for _, key := range []string{"state", "body", "title"} {
				if v, ok := in[key]; ok {
					h.issues[n][key] = v
				}
			}
		} else if r.Method != "GET" {
			return 0, nil
		}
		row := maps.Clone(h.issues[n])
		if _, ok := h.heads[n]; ok {
			row["pull_request"] = object{"url": fmt.Sprintf("https://api.github.com/repos/%s/pulls/%d", oracleRepo, n)}
		}
		return 200, row
	case parts[0] == "issues" && known && len(parts) == 3 && parts[2] == "comments":
		if r.Method == "POST" {
			text, _ := in["body"].(string)
			return 201, h.note(n, oracleOwner, text)
		}
		return h.page(query, append([]object{}, h.notes[n]...))
	case parts[0] == "issues" && len(parts) == 3 && parts[1] == "comments" && r.Method == "PATCH":
		for _, notes := range h.notes {
			for _, note := range notes {
				if strconv.Itoa(note["id"].(int)) == parts[2] {
					note["body"] = in["body"]
					return 200, note
				}
			}
		}
	case parts[0] == "issues" && known && len(parts) == 3 && parts[2] == "assignees":
		if r.Method == "POST" {
			list := []object{}
			for _, name := range in["assignees"].([]any) {
				list = append(list, object{"login": name})
			}
			h.issues[n]["assignees"] = list
			return 201, h.issues[n]
		}
	case parts[0] == "issues" && known && len(parts) >= 3 && parts[2] == "labels":
		names := h.labels(n)
		switch {
		case r.Method == "POST" && len(parts) == 3:
			for _, name := range in["labels"].([]any) {
				if !slices.Contains(names, name.(string)) {
					names = append(names, name.(string))
				}
			}
		case r.Method == "DELETE" && len(parts) == 4:
			if !slices.Contains(names, parts[3]) {
				return 404, object{"message": "Label does not exist"}
			}
			names = slices.DeleteFunc(names, func(s string) bool { return s == parts[3] })
		case r.Method != "GET":
			return 0, nil
		}
		h.issues[n]["labels"] = oracleLabels(names)
		return 200, h.issues[n]["labels"]
	case parts[0] == "issues" && known && len(parts) == 3 && (parts[2] == "events" || parts[2] == "timeline"):
		return 200, []object{}
	case parts[0] == "pulls" && known && len(parts) == 2 && r.Method == "GET":
		if strings.Contains(r.Header.Get("Accept"), "diff") {
			return 200, h.git("diff", h.trunk()+"..."+h.view(n)["head"].(object)["sha"].(string)) + "\n"
		}
		return 200, h.view(n)
	case parts[0] == "pulls" && known && len(parts) == 3 && parts[2] == "files" && r.Method == "GET":
		list := []object{}
		for name := range strings.Lines(h.git("diff", "--name-only", h.trunk()+"..."+h.view(n)["head"].(object)["sha"].(string))) {
			name = strings.TrimSpace(name)
			list = append(list, object{"filename": name, "status": "added", "additions": 1, "deletions": 0, "changes": 1, "patch": "@@ -0,0 +1 @@\n+line"})
		}
		return h.page(query, list)
	case parts[0] == "pulls" && known && len(parts) == 3 && (parts[2] == "reviews" || parts[2] == "comments" || parts[2] == "commits") && r.Method == "GET":
		return 200, []object{}
	case parts[0] == "pulls" && known && len(parts) == 3 && parts[2] == "merge" && r.Method == "PUT":
		return h.merge(n, in)
	case parts[0] == "commits" && len(parts) == 2 && r.Method == "GET":
		if sha := h.git("rev-parse", "--verify", "--quiet", parts[1]+"^{commit}"); sha != "" {
			return 200, object{"sha": sha, "commit": object{"tree": object{"sha": h.git("rev-parse", sha+"^{tree}")}}}
		}
	case parts[0] == "commits" && len(parts) == 3 && r.Method == "GET":
		sha, conclusion := parts[1], "success"
		if h.red != nil && h.red(sha) {
			conclusion = "failure"
		}
		switch parts[2] {
		case "check-runs":
			return 200, object{"total_count": 1, "check_runs": []object{{"id": 15, "name": "unit", "head_sha": sha, "status": "completed", "conclusion": conclusion,
				"started_at": "2026-12-01T00:00:00Z", "completed_at": "2026-12-01T00:01:00Z", "app": object{"slug": "github-actions"}, "html_url": "https://github.com/" + oracleRepo + "/runs/15"}}}
		case "status":
			return 200, object{"sha": sha, "state": "success", "total_count": 0, "statuses": []object{}}
		case "statuses":
			return 200, []object{}
		}
	case path == "actions/runs" && r.Method == "GET":
		return 200, object{"total_count": 0, "workflow_runs": []object{}}
	case strings.HasPrefix(path, "branches/") && strings.HasSuffix(path, "/protection") && r.Method == "GET":
		return 404, object{"message": "Branch not protected"}
	case strings.HasPrefix(path, "rules/branches/") && r.Method == "GET":
		return 200, []object{}
	case strings.HasPrefix(path, "git/ref/heads/") && r.Method == "GET":
		// Like GitHub, the branch's commit now, read from the bare origin: a
		// guarded queue merge checks the live base tip here.
		branch := strings.TrimPrefix(path, "git/ref/heads/")
		tip := h.tip(branch)
		if tip == "" {
			return 404, object{"message": "Not Found"}
		}
		return 200, object{"ref": "refs/heads/" + branch, "object": object{"sha": tip, "type": "commit"}}
	case strings.HasPrefix(path, "git/refs/heads/") && r.Method == "DELETE":
		ref := strings.TrimPrefix(path, "git/")
		if h.git("rev-parse", "--verify", "--quiet", ref) == "" {
			return 422, object{"message": "Reference does not exist"}
		}
		h.git("update-ref", "-d", ref)
		return 204, nil
	}
	return 0, nil
}

// graphql answers the mutations that move a pull request in and out of draft and
// that arm it. Like GitHub, it compares the head only when it arms.
func (h *oracleHost) graphql(data []byte) (int, any) {
	var in struct {
		Query     string
		Variables struct{ ID, Sha, Method string }
	}
	if json.Unmarshal(data, &in) != nil {
		return 0, nil
	}
	n, err := strconv.Atoi(strings.TrimPrefix(in.Variables.ID, "PR_"))
	if err != nil || h.issues[n] == nil {
		return 0, nil
	}
	refuse := func(kind, message string) (int, any) {
		return 200, object{"data": object{"enablePullRequestAutoMerge": nil},
			"errors": []object{{"type": kind, "path": []string{"enablePullRequestAutoMerge"}, "message": message}}}
	}
	for name, draft := range map[string]bool{"convertPullRequestToDraft": true, "markPullRequestReadyForReview": false} {
		if strings.Contains(in.Query, name) {
			h.issues[n]["draft"] = draft
			return 200, object{"data": object{name: object{"pullRequest": object{"isDraft": draft}}}}
		}
	}
	switch {
	case strings.Contains(in.Query, "enablePullRequestAutoMerge"):
		head := h.tip(h.heads[n])
		switch {
		case h.noAuto:
			return refuse("UNPROCESSABLE", "Auto merge is not allowed for this repository")
		case in.Variables.Sha != head:
			return refuse("UNPROCESSABLE", "Head sha didn't match the expected head sha")
		case h.states[n] != "blocked":
			return refuse("UNPROCESSABLE", "Pull request is in clean status")
		}
		h.issues[n]["auto_merge"] = object{"merge_method": strings.ToLower(in.Variables.Method)}
		return 200, object{"data": object{"enablePullRequestAutoMerge": object{"pullRequest": object{"headRefOid": head, "autoMergeRequest": object{"enabledAt": h.now()}}}}}
	case strings.Contains(in.Query, "disablePullRequestAutoMerge"):
		h.issues[n]["auto_merge"] = nil
		return 200, object{"data": object{"disablePullRequestAutoMerge": object{"pullRequest": object{"autoMergeRequest": nil}}}}
	}
	return 0, nil
}

func (h *oracleHost) page(query url.Values, list []object) (int, any) {
	if page := query.Get("page"); page != "" && page != "1" {
		return 200, []object{}
	}
	return 200, list
}

// merge lands a pull request on main, only at the head that was asked for.
func (h *oracleHost) merge(n int, in object) (int, any) {
	pr := h.view(n)
	head := pr["head"].(object)["sha"].(string)
	if in["sha"] != nil && in["sha"] != head {
		return 409, object{"message": "Head branch was modified. Review and try the merge again."}
	}
	if pr["state"] != "open" {
		return 405, object{"message": "Pull Request is not mergeable"}
	}
	base := h.tip(h.trunk())
	tree := h.git("merge-tree", "--write-tree", base, head)
	if strings.Contains(tree, "\n") || tree == "" {
		return 405, object{"message": "Pull Request is not mergeable"}
	}
	args := []string{"commit-tree", tree, "-p", base, "-m", fmt.Sprint("Merge #", n)}
	if in["merge_method"] == "merge" {
		args = append(args, "-p", head)
	}
	sha := h.git(args...)
	h.git("update-ref", "refs/heads/"+h.trunk(), sha, base)
	row := h.issues[n]
	when := h.now()
	row["state"], row["merged"], row["merged_at"], row["closed_at"], row["merge_commit_sha"], row["merged_head"] = "closed", true, when, when, sha, head
	return 200, object{"merged": true, "sha": sha, "message": "Pull Request successfully merged"}
}

// oracleSide is one checkout with its own home, host and origin.
type oracleSide struct {
	root, dir string
	env       []string
	host      *oracleHost
	native    bool
}

var oracleTools = strings.Fields(`awk basename bash cat chmod cksum cmp comm cp cut date dd diff dirname du env expr false file find
	grep head hostname id kill ln ls mkdir mkfifo mktemp mv nohup od paste perl ps pwd readlink realpath rm rmdir
	sed sh sha256sum shasum sleep sort stat stty tail tee test touch tr true tty uname uniq wc xargs`)

// oracleScripts is the scripts directory of the v0.29.0 release, which the
// repository no longer carries: it is read from Git history.
func oracleScripts(t *testing.T) string {
	t.Helper()
	return release029.Scripts(t)
}

func newOracleSide(t *testing.T, native bool, policy object, seed func(s *oracleSide, t *testing.T)) *oracleSide {
	t.Helper()
	// Not t.TempDir: a Unix socket's path must stay under about 100 bytes.
	root, err := os.MkdirTemp("", "orc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	if root, err = filepath.EvalSymlinks(root); err != nil {
		t.Fatal(err)
	}
	s := &oracleSide{root: root, dir: filepath.Join(root, "widget"), native: native}
	bin := filepath.Join(root, "bin")
	for _, dir := range []string{s.dir, bin, filepath.Join(root, "home", ".talos", "maps"), filepath.Join(root, "tmp"), filepath.Join(root, "run")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range oracleTools {
		for _, dir := range []string{"/usr/bin", "/bin", "/usr/sbin", "/sbin"} {
			if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
				if err := os.Symlink(filepath.Join(dir, name), filepath.Join(bin, name)); err != nil {
					t.Fatal(err)
				}
				break
			}
		}
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal("the scripts need python3:", err)
	}
	origin := filepath.Join(root, "origin.git")
	s.program(t, "python3", "exec "+python+` -B "$@"`)
	s.program(t, "curl", oracleSocket+"="+filepath.Join(root, "s")+" exec "+self+` -oracle-curl "$@"`)
	s.program(t, "talos", oracleSocket+"="+filepath.Join(root, "s")+" exec "+self+` "$@"`)
	// A remote is the fixture's own origin or it is refused, whoever asks.
	s.program(t, "git", `urls=$(`+git+` config --get-regexp '^(remote\..*\.(push)?url|url\..*)$' 2>/dev/null | cut -d' ' -f2- | sort -u)
case "$urls" in ''|"`+origin+`") ;; *) echo "remote $urls" >> "`+root+`/refused"; exit 97 ;; esac
for a; do case "$a" in *://*|*@*:*) echo "argument $a" >> "`+root+`/refused"; exit 97 ;; esac; done
[ -z "${GIT_ALLOW_PROTOCOL-file}" ] || GIT_ALLOW_PROTOCOL=file
export GIT_ALLOW_PROTOCOL
exec `+git+` "$@"`)
	home := filepath.Join(root, "home")
	s.env = []string{
		"HOME=" + home, "TALOS_HOME=" + filepath.Join(home, ".talos"), "PATH=" + bin, "TMPDIR=" + filepath.Join(root, "tmp"),
		"XDG_RUNTIME_DIR=" + filepath.Join(root, "run"), "LC_ALL=C", "TZ=UTC", "GITHUB_TOKEN=" + oracleToken,
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_TERMINAL_PROMPT=0", "GIT_ALLOW_PROTOCOL=file",
		"GIT_CEILING_DIRECTORIES=" + root, "TALOS_FLEET_DIR=" + filepath.Join(root, "fleet"), "TALOS_STATUSLINE_LINKS=0",
		"TALOS_SETTINGS_NO_OPEN=1", "TALOS_NOW=" + strconv.Itoa(oracleEpoch), "TALOS_RETRY_SLEEP_SCALE=0",
		"GIT_AUTHOR_NAME=oracle", "GIT_AUTHOR_EMAIL=oracle@example.invalid", "GIT_AUTHOR_DATE=1700000000 +0000",
		"GIT_COMMITTER_NAME=oracle", "GIT_COMMITTER_EMAIL=oracle@example.invalid", "GIT_COMMITTER_DATE=1700000000 +0000",
	}
	s.host = &oracleHost{issues: map[int]object{}, heads: map[int]string{}, notes: map[int][]object{},
		git: func(args ...string) string {
			cmd := exec.Command(git, args...)
			cmd.Dir, cmd.Env = origin, s.env
			out, _ := cmd.Output()
			return strings.TrimSpace(string(out))
		}}
	s.git(t, "init", "-q", "--template=", "-b", "main")
	s.git(t, "init", "-q", "--bare", "--template=", "-b", "main", origin)
	data, err := json.MarshalIndent(policy, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	s.write(t, "talos.pipeline.json", string(data)+"\n")
	s.write(t, "readme.txt", "widget\n")
	s.write(t, ".gitignore", ".talos/\n")
	s.git(t, "add", "-A")
	s.git(t, "commit", "-qm", "base")
	s.git(t, "remote", "add", "origin", origin)
	s.git(t, "push", "-qu", "origin", "main")
	seed(s, t)
	listener, err := net.Listen("unix", filepath.Join(root, "s"))
	if err != nil {
		t.Fatal(err)
	}
	server := &httptest.Server{Listener: listener, Config: &http.Server{Handler: s.host}}
	server.Start()
	t.Cleanup(server.Close)
	return s
}

func (s *oracleSide) program(t *testing.T, name, text string) {
	t.Helper()
	// A process started meanwhile would hold the file open for writing, and
	// nothing can execute it then.
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	if err := os.WriteFile(filepath.Join(s.root, "bin", name), []byte("#!/bin/sh\n"+text+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
}

func (s *oracleSide) write(t *testing.T, name, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(s.dir, name), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (s *oracleSide) git(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.Command(filepath.Join(s.root, "bin", "git"), args...)
	cmd.Dir, cmd.Env = s.dir, s.env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// branch pushes one commit on a branch of its own and goes back to main.
func (s *oracleSide) branch(t *testing.T, name, file string) string {
	t.Helper()
	s.git(t, "checkout", "-qb", name, "main")
	s.write(t, file, "line\n")
	s.git(t, "add", "-A")
	s.git(t, "commit", "-qm", file)
	s.git(t, "push", "-q", "origin", name)
	sha := s.git(t, "rev-parse", "HEAD")
	s.git(t, "checkout", "-q", "main")
	return sha
}

type oracleResult struct{ exit, stdout, stderr, writes, host, checkout, events string }

func (r oracleResult) parts() [][2]string {
	return [][2]string{{"exit", r.exit}, {"stdout", r.stdout}, {"stderr", r.stderr}, {"requests that write", r.writes},
		{"host afterwards", r.host}, {"checkout afterwards", r.checkout}, {"events", r.events}}
}

var (
	oracleTime   = regexp.MustCompile(`20[0-9]{2}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]+)?Z`)
	oraclePrompt = regexp.MustCompile(`(?m)^prompt_file=/.+$`)
	oracleCut    = regexp.MustCompile(`talos/queue/main-[0-9]{9,}`)
	oracleClock  = regexp.MustCompile(`"(duration_s|queued_s|wait_s)": ?[0-9]+`)
)

func (s *oracleSide) run(t *testing.T, args ...string) oracleResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(s.root, "bin", "talos"), args...)
	if !s.native {
		script, rest := "talos.sh", args
		switch args[0] {
		case "vcs", "worktree", "criteria", "config": // the scripts have a file for each of these
			script, rest = "pipeline-"+args[0]+".sh", args[1:]
		case "agents":
			script, rest = "pipeline-agent.sh", args[1:]
		}
		if args[0] == "eval" || args[0] == "gates" { // and for these, which talos.sh doesn't know
			script, rest = "pipeline-"+args[0]+".sh", args[1:]
		}
		cmd = exec.CommandContext(ctx, filepath.Join(s.root, "bin", "bash"), append([]string{filepath.Join(oracleScripts(t), script)}, rest...)...)
	}
	cmd.WaitDelay = time.Second
	var out, diag bytes.Buffer
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = s.dir, s.env, &out, &diag
	s.host.seen()
	_ = cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("%v did not stop\n%s\n%s", args, &out, &diag)
	}
	if text, err := os.ReadFile(filepath.Join(s.root, "refused")); err == nil {
		t.Fatalf("%v asked git for another remote: %s", args, text)
	}
	clean := func(text string) string {
		text = strings.ReplaceAll(text, s.root, "<fixture>")
		text = oracleCut.ReplaceAllString(text, "talos/queue/main-<cut>")
		return oracleTime.ReplaceAllString(text, "<time>")
	}
	s.host.mu.Lock()
	defer s.host.mu.Unlock()
	// A prompt is a file with a name made up for it: compare what it says.
	answer := oraclePrompt.ReplaceAllStringFunc(out.String(), func(line string) string {
		text, err := os.ReadFile(strings.TrimPrefix(line, "prompt_file="))
		if err != nil {
			return line
		}
		return "prompt_file=<prompt>\n" + string(text)
	})
	r := oracleResult{exit: strconv.Itoa(cmd.ProcessState.ExitCode()), stdout: clean(answer), stderr: clean(diag.String()),
		writes: clean(strings.Join(s.host.writes, "\n"))}
	if len(s.host.unknown) != 0 {
		t.Errorf("%v (native: %v) asked the made-up host for what it doesn't have:\n%s", args, s.native, strings.Join(s.host.unknown, "\n"))
	}
	if strings.Contains(out.String()+diag.String(), oracleToken) {
		t.Errorf("%v (native: %v) printed the token", args, s.native)
	}
	s.host.writes, s.host.unknown = nil, nil
	var host strings.Builder
	for _, n := range slices.Sorted(maps.Keys(s.host.issues)) {
		row := s.host.issues[n]
		fmt.Fprintf(&host, "#%d %s merged=%v labels=%q assignees=%v body=%q\n", n, row["state"], row["merged"] == true, s.host.labels(n), row["assignees"], row["body"])
		for _, note := range s.host.notes[n] {
			fmt.Fprintf(&host, "  %s: %s\n", note["user"].(object)["login"], strings.ReplaceAll(note["body"].(string), "\n", "\n    "))
		}
	}
	host.WriteString(s.host.git("for-each-ref"))
	r.host = clean(host.String())
	r.checkout = clean(strings.Join([]string{s.git(t, "rev-parse", "--symbolic-full-name", "HEAD"), s.git(t, "for-each-ref"),
		s.git(t, "worktree", "list"), s.git(t, "status", "--porcelain")}, "\n"))
	log, _ := os.ReadFile(filepath.Join(s.dir, ".git", "talos", "events.jsonl"))
	var events strings.Builder
	for line := range bytes.Lines(log) {
		var row object
		if json.Unmarshal(line, &row) != nil {
			events.Write(line)
			continue
		}
		for _, key := range []string{"run_id", "dispatch_id", "talos_version"} {
			if row[key] != nil {
				row[key] = "<" + key + ">"
			}
		}
		data, _ := json.Marshal(row)
		events.Write(append(data, '\n'))
	}
	r.events = oracleClock.ReplaceAllString(clean(events.String()), `"$1":0`)
	return r
}

// oracleDiff lists the lines that only one side has, in order.
func oracleDiff(want, got string) string {
	a, b := strings.Split(want, "\n"), strings.Split(got, "\n")
	same := make([][]int, len(a)+1)
	for i := range same {
		same[i] = make([]int, len(b)+1)
	}
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if a[i] == b[j] {
				same[i][j] = same[i+1][j+1] + 1
			} else {
				same[i][j] = max(same[i+1][j], same[i][j+1])
			}
		}
	}
	var out strings.Builder
	for i, j := 0, 0; i < len(a) || j < len(b); {
		switch {
		case i < len(a) && j < len(b) && a[i] == b[j]:
			i, j = i+1, j+1
		case j == len(b) || i < len(a) && same[i+1][j] >= same[i][j+1]:
			out.WriteString("  - " + a[i] + "\n")
			i++
		default:
			out.WriteString("  + " + b[j] + "\n")
			j++
		}
	}
	return out.String()
}

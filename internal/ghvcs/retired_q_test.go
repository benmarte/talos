package ghvcs

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// test-vcs.sh #171, #211, #346: read every page, never a partial result.
func TestRetiredQ_PagedPRsAndFiles(t *testing.T) {
	const base = `,"base":{"ref":"main","repo":{"full_name":"acme/widget"}}}`
	const pulls = "/pulls?state=open&per_page=100&base=main"
	for _, tc := range []struct {
		verb, path, first, last string
		args                    []string
	}{
		{"list-prs", pulls, `[{"number":1,"head":{"repo":{"full_name":"acme/widget"}}` + base + `]`,
			`[{"number":2,"head":{"repo":{"full_name":"other/widget"}}` + base + `,{"number":3,"head":{"repo":null}` + base + `]`, nil},
		{"pr-files", "/pulls/9/files?per_page=100", `[{"filename":"src/a"}]`, `[{"filename":".env"}]`, []string{"9"}},
	} {
		t.Run(tc.verb, func(t *testing.T) {
			next := repoPath + tc.path + "&page=2"
			f := newFixture(t).on("GET "+repoPath+tc.path, answer{status: 200, body: tc.first,
				header: map[string]string{"Link": `<https://api.github.com` + next + `>; rel="next"`}})
			f.on("GET "+next, ok(tc.last), refused(500, `{}`))
			a := f.adapter(t.TempDir())
			got := do(t, a, "", tc.verb, tc.args...)
			if tc.verb == "pr-files" {
				wantOut(t, got, 0, "src/a\n.env\n")
			} else {
				var prs []struct {
					Number            int
					BaseRefName       string
					IsCrossRepository bool
				}
				if got.code != 0 || json.Unmarshal([]byte(got.out), &prs) != nil || len(prs) != 3 {
					t.Fatalf("list-prs: %+v", got)
				}
				for i, pr := range prs {
					if pr.Number != i+1 || pr.BaseRefName != "main" || pr.IsCrossRepository != (i != 0) {
						t.Errorf("row %d: %+v", i, pr)
					}
				}
			}
			wantOut(t, do(t, a, "", tc.verb, tc.args...), 1, "")
		})
	}
}

// test-vcs.sh #61-78: canary validation, default protections and literal exemptions.
func TestRetiredQ_ForbiddenFiles(t *testing.T) {
	const allow = "TALOS_CFG_MERGE_FORBIDDEN_FILES_ALLOW="
	const deny = "TALOS_CFG_MERGE_FORBIDDEN_FILES="
	check := func(files string, env ...string) result {
		t.Helper()
		var rows []string
		for _, name := range strings.Fields(files) {
			rows = append(rows, `{"filename":`+dumps(name)+`}`)
		}
		f := newFixture(t).on("GET "+repoPath+"/pulls/9/files?per_page=100", ok("["+strings.Join(rows, ",")+"]"))
		return do(t, f.adapter(t.TempDir(), env...), "", "check-pr-files", "9")
	}
	const blocked = "id_rsa id_ecdsa id_ed25519 id_dsa deploy_id_rsa .ssh/id_rsa key.ppk store.jks x.keystore id_rsa.pub " +
		"bundle.pkcs12 passwords.kdbx client.ovpn .netrc home/.netrc _netrc home/_netrc .env .env.production server.pem"
	got := check(blocked)
	for _, name := range strings.Fields(blocked) {
		if got.code != 1 || !strings.Contains(got.out, "\n  "+name+"\n") {
			t.Errorf("%s not blocked: %+v", name, got)
		}
	}
	for _, pattern := range strings.Fields("* ** */* **/* [a-z]* *[!x]* config/* *.env ?env *netrc") {
		got := check("src/app.go", allow+pattern)
		if got.code != 1 || !strings.Contains(got.message, "forbidden_files_allow entry '"+pattern+"'") {
			t.Errorf("wildcard %q not rejected: %+v", pattern, got)
		}
	}
	for _, replace := range []string{"true", "false"} {
		got := check("src/app.go", deny+".env\nid_rsa\ncredentials.json", "TALOS_CFG_MERGE_FORBIDDEN_FILES_REPLACE="+replace, allow+"*")
		if got.code != 1 || !strings.Contains(got.message, "forbidden_files_allow entry '*'") {
			t.Errorf("literal deny set, replace=%s: %+v", replace, got)
		}
	}
	for _, got := range []result{
		check("src/key.ts release.asc vault.gpg public.der"),
		check(".env .netrc id_rsa.pub", allow+".env\n.netrc\nid_rsa.pub"),
		check(".env.example", deny+".env.example", allow+".env.example"),
	} {
		if got.code != 0 || !strings.Contains(got.out, "no forbidden files") {
			t.Errorf("benign or deliberately allowed: %+v", got)
		}
	}
	got = check(".env.example .env.production infra/prod.tfstate", deny+"*.tfstate", allow+".env.example")
	if got.code != 1 || strings.Contains(got.out, ".env.example") || !strings.Contains(got.out, ".env.production") || !strings.Contains(got.out, "infra/prod.tfstate") {
		t.Errorf("union and exemption: %+v", got)
	}
}

func TestRetiredQ_DecimalCheckWait(t *testing.T) {
	for wait, want := range map[string]int{"08": 2, "09": 2, "0031": 3} {
		f := checksFixture(t, runJSON("test", "queued", ""), "")
		a := f.adapter(t.TempDir(), "TALOS_CFG_MERGE_REQUIRED_CHECKS=test")
		got := do(t, a, "", "pr-checks-required", "9", "--wait", wait)
		if reads := len(f.sent("GET " + repoPath + "/pulls/9")); got.code != 2 || reads != want {
			t.Errorf("wait %s: %d reads, want %d: %+v", wait, reads, want, got)
		}
	}
}

func TestRetiredQ_LabelDataAndOrdinaryFailure(t *testing.T) {
	for _, verb := range []string{"label-issue", "label-pr"} {
		f := newFixture(t).on("POST "+repoPath+"/issues/5/labels", ok(`[]`))
		f.on("DELETE "+repoPath+"/issues/5/labels/a%20b", ok(`[]`))
		const label = "it's $(touch sentinel) x"
		got := do(t, f.adapter(t.TempDir()), "", verb, "5", "--add", label, "--remove", "a b")
		if writes := f.sent("POST "); got.code != 0 || len(writes) != 1 || writes[0].body != `{"labels": ["it's $(touch sentinel) x"]}` || len(f.sent("DELETE ")) != 1 {
			t.Errorf("%s: %+v, requests %v", verb, got, f.seen)
		}
	}
	f := newFixture(t).on("GET "+repoPath+"/pulls/429", refused(404, `{"message":"issue 429 not found"}`))
	got := do(t, f.adapter(t.TempDir()), "", "pr-head", "429")
	if got.code != 1 || len(f.seen) != 1 || strings.Contains(got.message, "rate-limited") {
		t.Errorf("bare 429 treated as a rate limit: %+v, %d requests", got, len(f.seen))
	}
}

func TestRetiredQ_IssueAssignment(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "body.md"), []byte("Details"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"self", "alice", "none", "preserve", "rejected", "unverified", "no identity"} {
		t.Run(name, func(t *testing.T) {
			const url = "https://github.com/acme/widget/issues/42"
			f := newFixture(t).on("POST "+repoPath+"/issues", ok(`{"number":42,"html_url":"`+url+`"}`))
			user := "operator1"
			var env []string
			if name == "alice" || name == "none" {
				user = name
				env = []string{"TALOS_CFG_ISSUES_ASSIGNEE=" + name}
			}
			const read = "GET " + repoPath + "/issues/42"
			const assign = "POST " + repoPath + "/issues/42/assignees"
			f.on("GET /user", ok(`{"login":"operator1"}`))
			f.on(read, ok(`{"assignees":[]}`), ok(`{"assignees":[{"login":"`+user+`"}]}`))
			f.on(assign, ok(`{}`))
			switch name {
			case "preserve":
				f.on(read, ok(`{"assignees":[{"login":"human"}]}`))
			case "rejected":
				f.on(assign, refused(422, `{"message":"not assignable"}`))
			case "unverified":
				f.on(read, ok(`{"assignees":[]}`))
			case "no identity":
				f.on("GET /user", refused(404, `{}`))
			}
			var notes bytes.Buffer
			ctx := WithDiagnostics(t.Context(), &notes)
			a := f.adapter(dir, env...)
			if name == "preserve" || name == "unverified" || name == "no identity" {
				if out, err := a.Do(ctx, "assign-issue", []string{"42"}, nil); err != nil || len(out) != 0 {
					t.Fatalf("assign: %s %v", out, err)
				}
			} else {
				if out, err := a.Do(ctx, "create-issue", []string{"t299", "body.md"}, nil); err != nil || string(out) != url+"\n" {
					t.Fatalf("create: %s %v", out, err)
				}
			}
			writes := f.sent(assign)
			if name == "none" || name == "preserve" || name == "no identity" {
				if len(writes) != 0 || name == "none" && (len(f.seen) != 1 || notes.Len() != 0) {
					t.Errorf("unexpected assignment: %v %s", f.seen, notes.String())
				}
			} else if len(writes) != 1 || writes[0].body != `{"assignees": ["`+user+`"]}` {
				t.Errorf("assignment: %v", writes)
			}
			if name == "self" || name == "alice" {
				if !strings.Contains(notes.String(), "assigned to "+user) {
					t.Errorf("missing verified assignment: %s", notes.String())
				}
			} else if name != "none" && name != "preserve" {
				if !strings.Contains(notes.String(), "WARNING") || strings.Contains(notes.String(), "assigned to operator1") {
					t.Errorf("unverified assignment: %s", notes.String())
				}
			}
		})
	}
}

func TestRetiredQ_EditPRBody(t *testing.T) {
	dir := t.TempDir()
	f := newFixture(t).on("PATCH "+repoPath+"/pulls/7", ok(`{}`))
	a := f.adapter(dir)
	const body = "Summary with it's $(touch sentinel) and `ticks`\n\nCloses #455"
	if err := os.WriteFile(filepath.Join(dir, "body.md"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args, stdin string
		code        int
	}{
		{"7 positional", "", 2}, {"7 --body-file", "", 2}, {"x --body-file body.md", "", 2},
		{"7 --body-file missing", "", 1}, {"7 --body-file -", strings.Repeat("x", 70000), 1},
		{"7 --body-file -", "Header is ${HEADER} here", 1}, {"7 --body-file -", "", 1},
	} {
		got := do(t, a, tc.stdin, "edit-pr-body", strings.Fields(tc.args)...)
		if got.code != tc.code {
			t.Errorf("%s: %+v", tc.args, got)
		}
	}
	if got := do(t, a, "", "edit-pr-body", "7", "--body-file", "body.md", "--dry-run"); got.code != 0 || !strings.Contains(got.out, "[dry-run]") || len(f.seen) != 0 {
		t.Fatalf("refusals and preview: %+v, requests %v", got, f.seen)
	}
	wantOut(t, do(t, a, "", "edit-pr-body", "7", "--body-file", "body.md"), 0, "edited pr=7 body\n")
	wantOut(t, do(t, a, "from stdin", "edit-pr-body", "7", "--body-file", "-"), 0, "edited pr=7 body\n")
	if writes := f.sent("PATCH "); len(writes) != 2 || writes[0].body != dumps(newObject("body", body)) || writes[1].body != `{"body": "from stdin"}` {
		t.Errorf("edits: %v", writes)
	}
}

// test-work-video-827.sh AC10: rerunning on a new head replaces the evidence
// comment, not the old head's uploads. The criteria tests select the files.
func TestRetiredQ_WalkEvidenceAcrossHeads(t *testing.T) {
	dir := t.TempDir()
	const folder = "login-signs-in-chromium"
	if err := os.Mkdir(filepath.Join(dir, folder), 0700); err != nil {
		t.Fatal(err)
	}
	files := []string{folder + "/video.webm", folder + "/test-finished-1.png"}
	for _, file := range files {
		if err := os.WriteFile(filepath.Join(dir, file), []byte("recording"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	f := newFixture(t).on("GET /user", ok(`{"login":"talos-bot"}`))
	f.on("GET "+repoPath, ok(`{"default_branch":"main","html_url":"https://github.com/acme/widget"}`))
	f.on("GET "+repoPath+"/git/ref/heads/talos-evidence", ok(`{"object":{"sha":"`+shaB+`"}}`))
	f.on("POST "+repoPath+"/issues/9/comments", ok(`{"html_url":"https://github.com/acme/widget/pull/9#c1"}`))
	f.on("PATCH "+repoPath+"/issues/comments/1", ok(`{"html_url":"https://github.com/acme/widget/pull/9#c1"}`))
	a := f.adapter(dir)
	comments := `[]`
	for i, head := range []string{shaA, shaB} {
		f.on("GET "+repoPath+"/pulls/9", ok(pullJSON(head, "[]")))
		f.on("GET "+repoPath+"/issues/9/comments?per_page=100", ok(comments))
		for _, file := range files {
			path := repoPath + "/contents/pr-9/" + head[:8] + "/" + strings.ReplaceAll(file, "/", "-")
			f.on("GET "+path+"?ref=talos-evidence", refused(404, `{}`))
			f.on("PUT "+path, answer{status: 201, body: `{}`})
		}
		got := do(t, a, "", "attach-files", "9", files[0], files[1])
		writes := f.sent([]string{"POST ", "PATCH "}[i])
		var payload struct{ Body string }
		if got.code != 0 || len(writes) != 1 || json.Unmarshal([]byte(writes[0].body), &payload) != nil || len(f.sent("POST ")) != 1 {
			t.Fatalf("head %s: %+v, writes %v", head, got, writes)
		}
		for _, part := range []string{"QA evidence for " + head[:8], "<!-- talos:qa-evidence -->", folder + "-video.webm", folder + "-test-finished-1.png"} {
			if !strings.Contains(payload.Body, part) {
				t.Errorf("missing %q: %s", part, payload.Body)
			}
		}
		comments = "[" + commentJSON(1, "talos-bot", payload.Body) + "]"
	}
}

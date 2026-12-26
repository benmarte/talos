package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

type label struct {
	Name        string `json:"name"`
	Color       string `json:"color"`
	Description string `json:"description"`
}

// Everything the pipeline reads or sets, in the order it is created: stage and
// approval labels, display-only stage markers, then operator overrides.
var pipelineLabels = [...]label{
	{"pipeline:ready", "0e8a16", "Queued for the pipeline — validator picks it up"},
	{"pipeline:confirmed", "1d76db", "Validated as real & in-scope — PM writes the spec"},
	{"pipeline:dev", "5319e7", "Spec ready — developer implements + opens PR"},
	{"pipeline:review", "fbca04", "PR open — QA then reviewer/security/docs"},
	{"pipeline:approved", "0e8a16", "All stages passed — orchestrator merges when CI is green"},
	{"pipeline:blocked", "b60205", "Halted — a human needs to act (see comments)"},
	{"pipeline:spec-unusable", "b60205", "With pipeline:blocked: parked on its own spec, holds no other issue"},
	{"pipeline:needs-owner", "d93f0b", "Waiting on an owner decision — the marker comment holds the question"},
	{"pipeline:merged", "fbca04", "Merged, but the issue close failed — the next sweep retries it"},
	{"pipeline:epic-decomposed", "c5def5", "Epic split into sub-issues — never routed to developer"},
	{"pipeline:epic-children-done", "c5def5", "All sub-issues closed but the epic's own acceptance boxes are still unticked — human review needed"},
	{"qa:pass", "c2e0c6", "QA verified acceptance criteria"},
	{"review:approved", "c2e0c6", "Code review approved"},
	{"security:approved", "c2e0c6", "Security review clear"},
	{"adversarial:approved", "c2e0c6", "Adversarial review clear"},
	{"docs:done", "c2e0c6", "Documentation updated"},
	{"talos:stage:validator", "ededed", "Display only: the issue's current Talos stage is validator"},
	{"talos:stage:pm", "ededed", "Display only: the issue's current Talos stage is pm"},
	{"talos:stage:designer", "ededed", "Display only: the issue's current Talos stage is designer"},
	{"talos:stage:developer", "ededed", "Display only: the issue's current Talos stage is developer"},
	{"talos:stage:reviewer", "ededed", "Display only: the issue's current Talos stage is reviewer"},
	{"talos:stage:security", "ededed", "Display only: the issue's current Talos stage is security"},
	{"talos:stage:adversarial", "ededed", "Display only: the issue's current Talos stage is adversarial"},
	{"talos:stage:docs", "ededed", "Display only: the issue's current Talos stage is docs"},
	{"talos:stage:qa", "ededed", "Display only: the issue's current Talos stage is qa"},
	{"spec:ready", "0e8a16", "Human-applied: issue body is already a usable spec — force-skips the PM stage"},
	{"skip-qa", "ededed", "Human-applied: skip QA/review/security gates (docs-only or hotfix); CI + forbidden-files still run"},
	{"epic", "e4e669", "Epic — planner decomposes into sub-issues"},
	{"p0", "b60205", "Priority: critical — dispatched first"},
	{"p1", "d93f0b", "Priority: high"},
	{"p2", "fbca04", "Priority: normal"},
	{"design:review", "fbca04", "Set by Talos: this design waits for an approver (design.approval: owner)"},
	{"design:approved", "0e8a16", "Added by a design approver: build this design. Only an account in design.approvers counts"},
	{"design:changes", "d93f0b", "Added by a design approver: change this design as a comment says"},
	{"talos:findings", "c5def5", "Pipeline-filed review findings: the queue skips it until removed; next --issue still runs it"},
}

var labelRepoPart = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

// LabelTarget binds the repository credential to its labels collection. The
// GitHub Projects credential must never be used for repository administration.
// A checkout can name a GitLab namespace, but only the operator's environment
// can authorize sending credentials to a self-hosted instance.
func (c *Client) LabelTarget(ctx context.Context, override string) (repo, endpoint, token string, err error) {
	if err := ctx.Err(); err != nil {
		return "", "", "", err
	}
	if c.getenv("TALOS_RESULT_READONLY") == "1" || c.getenv("TALOS_ROLE", "TALOS_DISPATCH_ID", "TALOS_RESULT_CONTEXT", "TALOS_RUN_PID", "TALOS_RUN_POLICY") != "" {
		return "", "", "", failure{2, "operator context required"}
	}
	if !c.plan.Compatible {
		return "", "", "", failure{2, "reason=" + c.plan.Reason}
	}
	host := c.plan.Host
	bad := failure{1, "invalid label target"}
	o := c.opts
	if github(host) {
		if h := c.getenv("GH_HOST"); host == "github" && h != "" && !strings.EqualFold(h, "github.com") {
			return "", "", "", bad
		}
		if override != "" {
			o.Repo = override
		}
	} else if host != "gitlab" || override != "" {
		return "", "", "", failure{2, "unsupported label target"}
	}
	if err := c.repository(ctx, host, &o); err != nil {
		return "", "", "", err
	}
	for part := range strings.SplitSeq(o.Repo, "/") {
		if !labelRepoPart.MatchString(part) || strings.HasPrefix(part, "-") {
			return "", "", "", bad
		}
	}
	if host == "gitlab" {
		u, err := url.Parse(o.Endpoint)
		if err != nil || u.ForceQuery || strings.ContainsAny(u.Path, "\\%") || u.RawPath != "" {
			return "", "", "", bad
		}
		for part := range strings.SplitSeq(u.Path, "/") {
			if part == "." || part == ".." {
				return "", "", "", bad
			}
		}
		if c.getenv("GITLAB_HOST", "GL_HOST") == "" && !strings.EqualFold(u.Host, "gitlab.com") {
			return "", "", "", failure{1, "set GITLAB_HOST for a self-hosted GitLab instance"}
		}
		root := strings.TrimSuffix(strings.TrimRight(o.Endpoint, "/"), "/api/v4")
		endpoint = root + "/api/v4/projects/" + url.PathEscape(o.Repo) + "/labels"
	} else {
		endpoint = "https://api.github.com/repos/" + o.Repo + "/labels"
	}
	token, err = c.credential(ctx, host, o.Endpoint)
	if err != nil {
		return "", "", "", err
	}
	if token == "" {
		return "", "", "", failure{1, "missing provider credential"}
	}
	return o.Repo, endpoint, token, nil
}

// BootstrapLabels creates each pipeline label, or resets the color and
// description of one that exists. It never renames or deletes a label, so it is
// safe to repeat after a partial failure.
func (c *Client) BootstrapLabels(ctx context.Context, override string, out io.Writer) error {
	repo, endpoint, token, err := c.LabelTarget(ctx, override)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "Bootstrapping pipeline labels in %s\n", repo)
	exists, update, prefix := http.StatusUnprocessableEntity, http.MethodPatch, ""
	if c.plan.Host == "gitlab" {
		exists, update, prefix = http.StatusConflict, http.MethodPut, "#"
	}
	for _, want := range pipelineLabels {
		want.Color = prefix + want.Color
		var got label
		mark, suffix := "+", ""
		status, err := labelRequest(ctx, http.MethodPost, endpoint, token, want, &got)
		if err == nil && status == exists {
			mark, suffix, got = "~", " (updated)", label{}
			edit := map[string]string{"color": want.Color, "description": want.Description}
			status, err = labelRequest(ctx, update, endpoint+"/"+url.PathEscape(want.Name), token, edit, &got)
		}
		if err == nil && status != http.StatusOK && status != http.StatusCreated {
			err = failure{1, fmt.Sprintf("HTTP %d", status)}
		}
		if err == nil && (!strings.EqualFold(got.Name, want.Name) || !strings.EqualFold(got.Color, want.Color)) {
			err = failure{1, "unverified response"}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return failure{1, fmt.Sprintf("failed to create or edit label '%s' in %s: %s", want.Name, repo, strings.TrimPrefix(err.Error(), "provider: "))}
		}
		fmt.Fprintf(out, "  %s %s%s\n", mark, want.Name, suffix)
	}
	fmt.Fprintln(out, "Done. Add 'pipeline:ready' to an issue to start the pipeline.")
	return nil
}

// HasLabel reports whether a GitLab project, or a group above it, has a label.
// GitLab answers 404 for a missing label and for a project the credential
// cannot see, so ask for the matching list instead.
func (c *Client) HasLabel(ctx context.Context, name string) (bool, error) {
	if c.plan.Host != "gitlab" {
		return false, failure{2, "unsupported label target"}
	}
	_, endpoint, token, err := c.LabelTarget(ctx, "")
	if err != nil {
		return false, err
	}
	var labels []label
	status, err := labelRequest(ctx, http.MethodGet, endpoint+"?per_page=100&search="+url.QueryEscape(name), token, nil, &labels)
	if err != nil {
		return false, err
	}
	if status != http.StatusOK || labels == nil {
		return false, failure{1, fmt.Sprintf("cannot read labels: HTTP %d", status)}
	}
	for _, l := range labels {
		if l.Name == name {
			return true, nil
		}
	}
	return false, nil
}

// labelRequest sends one request and decodes a successful answer. It does not
// follow redirects or repeat a write, and errors never carry the remote text,
// the URL or the credential.
func labelRequest(ctx context.Context, method, endpoint, token string, payload, result any) (int, error) {
	var body io.Reader
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return 0, err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil || req.URL.Scheme != "https" {
		return 0, failure{1, "invalid label target"}
	}
	req.GetBody = nil
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "talos")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := http.Client{Timeout: time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := client.Do(req)
	if err != nil {
		return 0, failure{1, "request failed; outcome unverified"}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return resp.StatusCode, nil
	}
	const limit = 1 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(data) > limit || !utf8.Valid(data) || json.Unmarshal(data, result) != nil {
		return 0, failure{1, "unreadable response; outcome unverified"}
	}
	return resp.StatusCode, nil
}

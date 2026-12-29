package azvcs

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

const (
	answerMax = 128 << 20 // bytes of one answer
	waitMax   = 60        // seconds of one retry wait
	wiqlMax   = 20000     // work items one flat query answers at most
	pageMax   = 20        // pages of 100 a scoreboard read follows
)

// apiError is a request that got no usable answer.
type apiError struct {
	status     int    // the HTTP status, 0 without one
	message    string // cleaned, without credentials
	typeKey    string // the error type Azure DevOps names
	limited    bool   // refused for the rate limit: safe to repeat
	unanswered bool   // nothing says whether the request would be refused
	ambiguous  bool   // a write that may have been applied
	after      int    // Retry-After in seconds
}

func (e *apiError) Error() string {
	text := e.message
	if e.status != 0 {
		text = fmt.Sprintf("HTTP %d: %s", e.status, e.message)
	}
	if e.ambiguous {
		text += " (outcome unknown: the write may have been applied; look before repeating it)"
	}
	return text
}

// code is the status as the messages print it.
func (e *apiError) code() string {
	if e.status == 0 {
		return "none"
	}
	return strconv.Itoa(e.status)
}

// request is one call. path starts with "/" and follows the organization URL.
type request struct {
	method string
	path   string
	body   any
	patch  bool // the body is a JSON patch document
	read   bool // a POST that changes nothing
}

func basicCredentials(token string) string {
	return base64.StdEncoding.EncodeToString([]byte(":" + token))
}

var limitPhrase = regexp.MustCompile(`(?i)HTTP 429|API rate limit exceeded|secondary rate limit|abuse detection|rate limited|too many requests`)

// do sends a request and decodes its answer; an empty answer is nil. Only a
// refusal for the rate limit is repeated: a write without a reliable answer
// ends the call with its outcome held as unknown.
func (c *call) do(r request) (any, *apiError) {
	value, err := c.exchange(r)
	if err != nil {
		c.shared.lastErr = err
		if err.ambiguous {
			c.shared.ambiguous = true
		}
	}
	return value, err
}

func (c *call) exchange(r request) (any, *apiError) {
	if c.a.api == "" {
		return nil, &apiError{message: "needs the organization and project — set vcs.azure.org_url and vcs.azure.project"}
	}
	if c.a.authErr != "" {
		return nil, &apiError{message: c.a.authErr}
	}
	var body []byte
	if r.body != nil {
		var err error
		if body, err = encodeBody(r.body); err != nil {
			return nil, &apiError{message: "the request body cannot be encoded"}
		}
	}
	max, scale := c.retryPolicy()
	for attempt := 1; ; attempt++ {
		value, failed := c.once(r, body)
		if failed == nil || !failed.limited {
			return value, failed
		}
		if attempt > max {
			c.say("pipeline-vcs: %s: rate-limited; exhausted %d retries; last error: %s", c.verb, max, failed.Error())
			return nil, failed
		}
		wait := failed.after
		if wait <= 0 {
			wait = 1 << min(attempt, 6)
		}
		wait = min(wait, waitMax)
		c.say("pipeline-vcs: %s: rate-limited, retry %d/%d in %ds", c.verb, attempt, max, wait)
		if !c.sleep(time.Duration(float64(wait) * scale * float64(time.Second))) {
			return nil, &apiError{message: "stopped while waiting for the rate limit", unanswered: true}
		}
	}
}

// retryPolicy returns limits.max_retries and TALOS_RETRY_SLEEP_SCALE. A guarded
// merge is never repeated: a delayed one would run without its checks.
func (c *call) retryPolicy() (int, float64) {
	max, err := strconv.Atoi(c.a.cfg("limits.max_retries"))
	if err != nil || max < 0 {
		max = 5
	}
	if c.guarded {
		max = 0
	}
	scale := 1.0
	if raw, ok := c.a.env["TALOS_RETRY_SLEEP_SCALE"]; ok && raw != "" {
		if v, err := strconv.ParseFloat(raw, 64); err == nil && v >= 0 && v <= 1000 {
			scale = v
		}
	}
	return max, scale
}

// sleep waits, and reports false when the call was cancelled meanwhile.
func (c *call) sleep(d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return c.ctx.Err() == nil
	case <-c.ctx.Done():
		return false
	}
}

func encodeBody(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// once makes a single attempt. The client follows no redirect, so the token
// goes to the organization's host only.
func (c *call) once(r request, body []byte) (any, *apiError) {
	write := r.method != http.MethodGet && !r.read
	if c.ctx.Err() != nil {
		return nil, &apiError{message: "stopped before the request was sent", unanswered: true}
	}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(c.ctx, r.method, c.a.api+r.path, reader)
	if err != nil {
		return nil, &apiError{message: "the request URL is not valid"}
	}
	req.Header.Set("Authorization", c.a.auth)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "talos")
	req.Header.Set("X-TFS-FedAuthRedirect", "Suppress")
	if body != nil {
		media := "application/json"
		if r.patch {
			media = "application/json-patch+json"
		}
		req.Header.Set("Content-Type", media)
	}
	resp, err := c.a.client.Do(req)
	if err != nil {
		var op *net.OpError
		unsent := errors.As(err, &op) && op.Op == "dial"
		var wrapped *url.Error
		if errors.As(err, &wrapped) {
			err = wrapped.Err
		}
		return nil, &apiError{message: "no answer from Azure DevOps: " + c.clean(err.Error()),
			unanswered: true, ambiguous: write && !unsent}
	}
	defer resp.Body.Close()
	data, readErr := io.ReadAll(io.LimitReader(resp.Body, answerMax+1))
	return c.judge(resp, data, readErr, write)
}

// judge turns an answer into a value or an error.
func (c *call) judge(resp *http.Response, data []byte, readErr error, write bool) (any, *apiError) {
	status := resp.StatusCode
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	trimmed := bytes.TrimSpace(data)
	page := strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/html") ||
		bytes.HasPrefix(trimmed, []byte("<"))
	switch {
	case status >= 300 && status < 400:
		return nil, &apiError{status: status, message: "a redirect, not followed (is the token accepted?)"}
	case status >= 200 && status < 300:
		if status == http.StatusNonAuthoritativeInfo || page {
			return nil, &apiError{status: status, message: "a sign-in page instead of an answer (is the token accepted?)", ambiguous: write}
		}
		if readErr != nil || len(data) > answerMax {
			return nil, &apiError{status: status, message: "the answer could not be read whole", unanswered: true, ambiguous: write}
		}
		if len(trimmed) == 0 {
			return nil, nil
		}
		value, err := decode(trimmed)
		if err != nil {
			return nil, &apiError{status: status, message: "the answer is not JSON", unanswered: true, ambiguous: write}
		}
		return value, nil
	}
	failed := &apiError{status: status, message: http.StatusText(status)}
	if value, err := decode(trimmed); err == nil && !page {
		if text := str(field(value, "message")); text != "" {
			failed.message = c.clean(text)
		}
		failed.typeKey = str(field(value, "typeKey"))
	}
	if failed.message == "" {
		failed.message = "refused"
	}
	failed.limited = status == http.StatusTooManyRequests ||
		!write && !page && limitPhrase.Match(trimmed[:min(len(trimmed), 4096)])
	failed.unanswered = status >= 500 || failed.limited || status == http.StatusRequestTimeout
	failed.ambiguous = write && (status >= 500 || status == http.StatusRequestTimeout)
	if after, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); err == nil {
		failed.after = after
	}
	return nil, failed
}

// clean makes a foreign text safe to print: no credentials, no control
// characters, one short line.
func (c *call) clean(text string) string {
	text = strings.Join(strings.Fields(printable(c.a.redact(text))), " ")
	if utf8.RuneCountInString(text) > 300 {
		text = cut(text, 300) + "..."
	}
	return text
}

// tolerated forgets a failure that the verb goes on without.
func (c *call) tolerated() { c.shared.lastErr = nil }

func (c *call) get(path string) (any, *apiError) {
	return c.do(request{method: http.MethodGet, path: path})
}

// unreadable is the error of an answer of an unexpected shape.
func (c *call) unreadable(what string) *apiError {
	err := &apiError{message: "unreadable " + what}
	c.shared.lastErr = err
	return err
}

// values reads the "value" list of an answer.
func (c *call) values(path string) ([]any, *apiError) {
	answer, err := c.get(path)
	if err != nil {
		return nil, err
	}
	rows, ok := field(answer, "value").([]any)
	if !ok {
		return nil, c.unreadable("list")
	}
	return rows, nil
}

// webBase returns the organization URL that printed links use.
func (c *call) webBase() string {
	if strings.Contains(c.a.opts.Org, "://") {
		return c.a.opts.Org
	}
	return c.a.api
}

// projectPath returns "/<project>", encoded once, "" without a project.
func (c *call) projectPath() string {
	if c.a.api == "" || c.a.opts.Project == "" {
		return ""
	}
	return "/" + quote(c.a.opts.Project, "")
}

// gitBase returns the path of the repository, "" when a part is missing.
func (c *call) gitBase() string {
	project := c.projectPath()
	if project == "" || c.shared.repo == "" {
		return ""
	}
	return project + "/_apis/git/repositories/" + quote(c.shared.repo, "")
}

const (
	stable       = "api-version=7.1"
	threadsAPI   = "api-version=7.1-preview.1"
	wiCommentAPI = "api-version=7.1-preview.3"
)

// ── Work items ───────────────────────────────────────────────────────────────

// workItem reads a work item with everything it has.
func (c *call) workItem(id string) (map[string]any, *apiError) {
	answer, err := c.get("/_apis/wit/workItems/" + quote(id, "") + "?$expand=all&" + stable)
	if err != nil {
		return nil, err
	}
	item, ok := answer.(map[string]any)
	if !ok {
		return nil, c.unreadable("work item")
	}
	return item, nil
}

func fieldPatch(op, name string, value any) map[string]any {
	return map[string]any{"op": op, "path": "/fields/" + name, "value": value}
}

// patchWorkItem changes a work item's fields.
func (c *call) patchWorkItem(id string, patch ...any) *apiError {
	_, err := c.do(request{method: http.MethodPatch, path: "/_apis/wit/workitems/" + quote(id, "") + "?" + stable,
		body: patch, patch: true})
	return err
}

// query runs a WIQL query and reads the named fields of every hit, in the
// query's order. A hit that cannot be read fails the whole list.
func (c *call) query(wiql string, fields ...string) ([]any, *apiError) {
	project := c.projectPath()
	if c.a.api != "" && project == "" {
		err := &apiError{message: "needs the organization and project — set vcs.azure.org_url and vcs.azure.project"}
		c.shared.lastErr = err
		return nil, err
	}
	answer, err := c.do(request{method: http.MethodPost, path: project + "/_apis/wit/wiql?" + stable,
		body: map[string]any{"query": wiql}, read: true})
	if err != nil {
		return nil, err
	}
	refs, ok := field(answer, "workItems").([]any)
	if !ok {
		return nil, c.unreadable("work item list")
	}
	ids := make([]string, 0, len(refs))
	for _, ref := range refs {
		id, ok := integer(field(ref, "id"))
		if !ok {
			return nil, c.unreadable("work item list")
		}
		ids = append(ids, strconv.FormatInt(id, 10))
	}
	suffix := "&fields=" + quote(strings.Join(fields, ","), ",") + "&" + stable
	if at := str(field(answer, "asOf")); at != "" {
		suffix = "&asOf=" + quote(at, "") + suffix
	}
	out := make([]any, 0, len(ids))
	for start := 0; start < len(ids); start += 200 {
		batch := ids[start:min(start+200, len(ids))]
		rows, err := c.values("/_apis/wit/workitems?ids=" + strings.Join(batch, ",") + suffix)
		if err != nil {
			return nil, err
		}
		byID := map[string]any{}
		for _, row := range rows {
			if id, ok := integer(field(row, "id")); ok {
				byID[strconv.FormatInt(id, 10)] = row
			}
		}
		for _, id := range batch {
			row, ok := byID[id]
			if !ok {
				return nil, c.unreadable("work item list")
			}
			out = append(out, row)
		}
	}
	return out, nil
}

// ── Pull requests ────────────────────────────────────────────────────────────

// pullRequest reads a pull request by its id, which is unique in the
// organization.
func (c *call) pullRequest(id string) (map[string]any, *apiError) {
	answer, err := c.get("/_apis/git/pullrequests/" + quote(id, "") + "?" + stable)
	if err != nil {
		return nil, err
	}
	pr, ok := answer.(map[string]any)
	if !ok {
		return nil, c.unreadable("pull request")
	}
	return pr, nil
}

// ownPath returns the path of a pull request in its own project and repository.
func (c *call) ownPath(pr map[string]any) (string, *apiError) {
	project, repo := str(field(pr, "repository", "project", "id")), str(field(pr, "repository", "id"))
	number, ok := integer(pr["pullRequestId"])
	if project == "" || repo == "" || !ok {
		return "", c.unreadable("pull request")
	}
	return "/" + quote(project, "") + "/_apis/git/repositories/" + quote(repo, "") + "/pullRequests/" +
		strconv.FormatInt(number, 10), nil
}

// updatePR changes a pull request where it lives and returns what it became.
func (c *call) updatePR(pr map[string]any, change map[string]any) (any, *apiError) {
	path, err := c.ownPath(pr)
	if err != nil {
		return nil, err
	}
	return c.do(request{method: http.MethodPatch, path: path + "?" + stable, body: change})
}

// linkedWorkItems returns the ids of the work items linked to a pull request.
func (c *call) linkedWorkItems(id string) ([]string, *apiError) {
	pr, err := c.pullRequest(id)
	if err != nil {
		return nil, err
	}
	path, err := c.ownPath(pr)
	if err != nil {
		return nil, err
	}
	rows, err := c.values(path + "/workitems?" + stable)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, row := range rows {
		n, ok := integer(field(row, "id"))
		if !ok {
			return nil, c.unreadable("list of linked work items")
		}
		out = append(out, strconv.FormatInt(n, 10))
	}
	return out, nil
}

// prPage reads one page of the repository's pull requests.
func (c *call) prPage(status, target string, top, skip int) ([]any, *apiError) {
	base := c.gitBase()
	if base == "" {
		if c.shared.repo == "" {
			c.say("pipeline-vcs: %s: cannot resolve Azure repository; set vcs.repo", c.verb)
		}
		err := &apiError{message: "needs org/project/repo (vcs.azure.org_url, vcs.azure.project, vcs.repo)"}
		c.shared.lastErr = err
		return nil, err
	}
	path := base + "/pullrequests?searchCriteria.status=" + status
	if target != "" {
		if !strings.HasPrefix(target, "refs/") {
			target = "refs/heads/" + target
		}
		path += "&searchCriteria.targetRefName=" + quote(target, "/")
	}
	return c.values(fmt.Sprintf("%s&$top=%d&$skip=%d&%s", path, top, skip, stable))
}

// prPages reads every page of a status, up to ten full ones. capped reports
// that more may exist; partial says whether the caller can use such a list.
func (c *call) prPages(status string, partial bool) (all []any, capped, ok bool) {
	const top, most = 1000, 10000
	all = []any{}
	for skip := 0; ; {
		page, err := c.prPage(status, "", top, skip)
		if err != nil {
			return nil, false, false
		}
		all = append(all, page...)
		if len(page) != top {
			return all, false, true
		}
		if skip += top; skip < most {
			continue
		}
		if page, err = c.prPage(status, "", 1, skip); err != nil {
			return nil, false, false
		}
		if len(page) == 0 {
			return all, false, true
		}
		if !partial {
			c.say("pipeline-vcs: %s: Azure PR list exceeds %d records; a partial list is not printed", c.verb, skip)
			return nil, false, false
		}
		return all, true, true
	}
}

// linkedPRs returns the ids of the pull requests a work item links to; the
// links look like vstfs:///Git/PullRequestId/<project>%2F<repo>%2F<id>.
func linkedPRs(item map[string]any) []string {
	out := []string{}
	relations, _ := item["relations"].([]any)
	for _, relation := range relations {
		link := str(field(relation, "url"))
		if str(field(relation, "rel")) != "ArtifactLink" || !strings.HasPrefix(link, "vstfs:///Git/PullRequestId/") {
			continue
		}
		link = strings.NewReplacer("%2F", "/", "%2f", "/").Replace(link)
		if id := link[strings.LastIndex(link, "/")+1:]; numeric(id) {
			out = append(out, id)
		}
	}
	return out
}

// post creates something below the repository.
func (c *call) post(path string, body any) *apiError {
	_, err := c.do(request{method: http.MethodPost, path: path, body: body})
	return err
}

func threadBody(text string) map[string]any {
	return map[string]any{
		"comments": []any{map[string]any{"parentCommentId": 0, "content": text, "commentType": 1}},
		"status":   1,
	}
}

// postThread adds a comment thread to a pull request.
func (c *call) postThread(base, pr, text string) *apiError {
	return c.post(base+"/pullRequests/"+pr+"/threads?"+threadsAPI, threadBody(text))
}

// identity asks who the token belongs to.
func (c *call) identity() (map[string]any, *apiError) {
	answer, err := c.get("/_apis/connectionData?" + threadsAPI)
	if err != nil {
		return nil, err
	}
	user, ok := field(answer, "authenticatedUser").(map[string]any)
	if !ok {
		return nil, c.unreadable("connection data")
	}
	return user, nil
}

// ── JSON values ──────────────────────────────────────────────────────────────

// decode reads one JSON document, numbers kept as they are written.
func decode(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("more than one JSON document")
	}
	return value, nil
}

// field walks objects by key, nil when a step is missing.
func field(v any, path ...string) any {
	for _, key := range path {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[key]
	}
	return v
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func integer(v any) (int64, bool) {
	text := ""
	switch t := v.(type) {
	case json.Number:
		text = t.String()
	case string:
		text = t
	default:
		return 0, false
	}
	n, err := strconv.ParseInt(text, 10, 64)
	return n, err == nil
}

// truthy is the truth of a value as the reference's readers took it.
func truthy(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case string:
		return t != ""
	case json.Number:
		f, err := t.Float64()
		return err != nil || f != 0
	case []any:
		return len(t) > 0
	case map[string]any:
		return len(t) > 0
	}
	return true
}

// ordered is an object printed in the order its keys were set.
type ordered struct {
	keys []string
	vals map[string]any
}

// record builds an object from alternating keys and values.
func record(pairs ...any) *ordered {
	o := &ordered{vals: map[string]any{}}
	for i := 0; i+1 < len(pairs); i += 2 {
		o.set(pairs[i].(string), pairs[i+1])
	}
	return o
}

// sortedRecord copies an answer's object: az printed its keys sorted.
func sortedRecord(m map[string]any) *ordered {
	o := &ordered{vals: make(map[string]any, len(m))}
	for key := range m {
		o.keys = append(o.keys, key)
	}
	sort.Strings(o.keys)
	for key, value := range m {
		o.vals[key] = value
	}
	return o
}

func (o *ordered) set(key string, value any) {
	if _, ok := o.vals[key]; !ok {
		o.keys = append(o.keys, key)
	}
	o.vals[key] = value
}

// encoder writes JSON in one of the two layouts the verbs print.
type encoder struct {
	out    strings.Builder
	indent bool // az's layout: two spaces a level, characters as they are
}

// pyJSON is one line with ", " and ": ", every other character than ASCII escaped.
func pyJSON(v any) string {
	e := &encoder{}
	e.value(v, 0)
	return e.out.String()
}

// azJSON is the layout of `az ... --output json`.
func azJSON(v any) string {
	e := &encoder{indent: true}
	e.value(v, 0)
	return e.out.String()
}

func (e *encoder) gap(depth int, first bool) {
	switch {
	case e.indent:
		if !first {
			e.out.WriteByte(',')
		}
		e.out.WriteString("\n" + strings.Repeat("  ", depth))
	case !first:
		e.out.WriteString(", ")
	}
}

func (e *encoder) value(v any, depth int) {
	switch t := v.(type) {
	case nil:
		e.out.WriteString("null")
	case bool:
		e.out.WriteString(strconv.FormatBool(t))
	case int:
		e.out.WriteString(strconv.Itoa(t))
	case int64:
		e.out.WriteString(strconv.FormatInt(t, 10))
	case json.Number:
		e.out.WriteString(numberText(t))
	case string:
		e.text(t)
	case []string:
		list := make([]any, len(t))
		for i, s := range t {
			list[i] = s
		}
		e.value(list, depth)
	case []any:
		if len(t) == 0 {
			e.out.WriteString("[]")
			return
		}
		e.out.WriteByte('[')
		for i, item := range t {
			e.gap(depth+1, i == 0)
			e.value(item, depth+1)
		}
		e.close(']', depth)
	case map[string]any:
		e.value(sortedRecord(t), depth)
	case *ordered:
		if len(t.keys) == 0 {
			e.out.WriteString("{}")
			return
		}
		e.out.WriteByte('{')
		for i, key := range t.keys {
			e.gap(depth+1, i == 0)
			e.text(key)
			e.out.WriteString(": ")
			e.value(t.vals[key], depth+1)
		}
		e.close('}', depth)
	default:
		e.text(fmt.Sprint(t))
	}
}

func (e *encoder) close(bracket byte, depth int) {
	if e.indent {
		e.out.WriteString("\n" + strings.Repeat("  ", depth))
	}
	e.out.WriteByte(bracket)
}

func (e *encoder) text(s string) {
	e.out.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			e.out.WriteByte('\\')
			e.out.WriteRune(r)
		case r == '\n':
			e.out.WriteString(`\n`)
		case r == '\r':
			e.out.WriteString(`\r`)
		case r == '\t':
			e.out.WriteString(`\t`)
		case r == '\b':
			e.out.WriteString(`\b`)
		case r == '\f':
			e.out.WriteString(`\f`)
		case r < 0x20 || !e.indent && r > 0x7e && r <= 0xffff:
			fmt.Fprintf(&e.out, `\u%04x`, r)
		case !e.indent && r > 0xffff:
			high, low := utf16.EncodeRune(r)
			fmt.Fprintf(&e.out, `\u%04x\u%04x`, high, low)
		default:
			e.out.WriteRune(r)
		}
	}
	e.out.WriteByte('"')
}

// numberText prints a number as Python prints it: a whole one as it is, any
// other as the shortest text of its double.
func numberText(n json.Number) string {
	text := n.String()
	if !strings.ContainsAny(text, ".eE") {
		return text
	}
	f, err := n.Float64()
	if err != nil {
		return text
	}
	science := strconv.FormatFloat(f, 'e', -1, 64)
	exponent, err := strconv.Atoi(science[strings.IndexByte(science, 'e')+1:])
	if err == nil && f != 0 && (exponent < -4 || exponent >= 16) {
		return science
	}
	fixed := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.Contains(fixed, ".") {
		fixed += ".0"
	}
	return fixed
}

// ── Text ─────────────────────────────────────────────────────────────────────

// numeric reports whether an id is digits only. Ids go into URL paths.
func numeric(id string) bool {
	if id == "" {
		return false
	}
	for i := 0; i < len(id); i++ {
		if id[i] < '0' || id[i] > '9' {
			return false
		}
	}
	return true
}

// quote percent-encodes a text once, as one URL segment; the characters in safe
// stay.
func quote(s, safe string) string {
	var out strings.Builder
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' ||
			strings.IndexByte("-_.~", b) >= 0 || strings.IndexByte(safe, b) >= 0 {
			out.WriteByte(b)
		} else {
			fmt.Fprintf(&out, "%%%02X", b)
		}
	}
	return out.String()
}

// unquote decodes every %XX once; false when the result is not UTF-8. A "%" that
// starts no escape is a "%".
func unquote(s string) (string, bool) {
	var out []byte
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			if b, err := strconv.ParseUint(s[i+1:i+3], 16, 8); err == nil {
				out = append(out, byte(b))
				i += 2
				continue
			}
		}
		out = append(out, s[i])
	}
	return string(out), utf8.Valid(out)
}

// printable replaces every control character with a space.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}

// splitLines splits at every line boundary Unicode has; a final one opens no
// further line.
func splitLines(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		end := i + size
		switch r {
		case '\n', '\v', '\f', 0x1c, 0x1d, 0x1e, 0x85, 0x2028, 0x2029:
		case '\r':
			if end < len(s) && s[end] == '\n' {
				end++
			}
		default:
			i = end
			continue
		}
		out = append(out, s[start:i])
		start, i = end, end
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}

func sorted(list []string) []string {
	sort.Strings(list)
	return list
}

// cut returns at most n characters.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	count := 0
	for i := range s {
		if count == n {
			return s[:i]
		}
		count++
	}
	return s
}

// fold prepares a name for a comparison without case.
func fold(s string) string {
	return strings.ReplaceAll(strings.ToLower(s), "ß", "ss")
}

var stampPattern = regexp.MustCompile(`^(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d+))?`)

// stampKey makes a timestamp comparable as text. The fraction is compared as
// digits: "00Z" would sort after "00.5Z".
func stampKey(at string) string {
	m := stampPattern.FindStringSubmatch(at)
	if m == nil {
		return ""
	}
	fraction := m[2]
	if len(fraction) < 9 {
		fraction += strings.Repeat("0", 9-len(fraction))
	}
	return m[1] + "." + fraction
}

// instant parses a timestamp; one without a zone is UTC.
func instant(at string) (time.Time, bool) {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999"} {
		if t, err := time.Parse(layout, at); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

package ghvcs

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/benmarte/talos/internal/review"
)

// Each read has its own authenticated session. In particular, the detail read
// after pagination must not reuse the snapshot that supplied pr-head.
func (a *Adapter) reviewRead(ctx context.Context, pr int) (*run, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if pr <= 0 {
		return nil, &commandError{code: 1, message: "github: invalid pull request number"}
	}
	s := &session{a: a, ctx: ctx}
	r := s.start("required-roles", nil)
	if err := r.init(); err != nil {
		return nil, r.reviewError("cannot initialize GitHub review read")
	}
	return r, nil
}

func (r *run) reviewError(reason string) error {
	code := 1
	if r.limited > 0 {
		r.warnf("rate-limited reset=%d", r.limited)
		code = rateLimitStatus
	}
	r.complain("%s", reason)
	return &commandError{code: code, message: strings.TrimSpace(r.s.redact(r.stderr.String())), cause: r.ctx.Err()}
}

// PullDetail retains the REST count, title and labels omitted or normalized by view-pr.
func (a *Adapter) PullDetail(ctx context.Context, pr int) (review.PullDetail, error) {
	r, err := a.reviewRead(ctx, pr)
	if err != nil {
		return review.PullDetail{}, err
	}
	res := r.get(r.pullPath(strconv.Itoa(pr)))
	if res.status != http.StatusOK || res.next != "" || !utf8.Valid(res.body) {
		return review.PullDetail{}, r.reviewError("cannot read pull request")
	}
	detail, err := review.ParsePullDetail(res.body)
	if err != nil || detail.Head == "" || detail.ChangedFiles < 0 {
		return review.PullDetail{}, r.reviewError("unreadable pull request head or file count")
	}
	return detail, nil
}

// PullFiles keeps both sides of renames and copies. Decode one page at a time
// so the REST patches are not retained for the lifetime of a large file list.
func (a *Adapter) PullFiles(ctx context.Context, pr int) ([]review.ChangedFile, error) {
	r, err := a.reviewRead(ctx, pr)
	if err != nil {
		return nil, err
	}
	resource := r.pullPath(strconv.Itoa(pr)) + "/files"
	suffix := strings.TrimPrefix(resource, r.api)
	path := resource + "?per_page=100"
	var files []review.ChangedFile
	seen := make(map[string]bool)
	for page := 1; ; page++ {
		res := r.get(path)
		if res.status != http.StatusOK || !utf8.Valid(res.body) {
			return nil, r.reviewError("cannot read pull request files")
		}
		rows, err := review.ParsePullFiles(res.body)
		// GitHub stops at 3000 files, so even exactly that many is ambiguous.
		if err != nil || len(rows) == 0 || len(rows) > 100 || len(files)+len(rows) >= 3000 {
			return nil, r.reviewError("incomplete pull request file list")
		}
		for _, row := range rows {
			if row.Filename == "" || row.Status == "" || seen[row.Filename] {
				return nil, r.reviewError("unreadable or repeated pull request file")
			}
			seen[row.Filename] = true
		}
		if files == nil {
			files = rows
		} else {
			files = append(files, rows...)
		}
		if res.next == "" {
			return files, nil
		}
		next, refused := a.relative(res.next)
		if refused != "" || !nextFilesPage(next, r.api, suffix, page+1) {
			return nil, r.reviewError("refusing unexpected pull request files pagination link")
		}
		path = next
	}
}

// GitHub can canonicalize /repos/owner/name to /repositories/<id> in Link.
// A page of another resource, or a skipped/repeated page, is not evidence.
func nextFilesPage(next, api, suffix string, page int) bool {
	path, query, _ := strings.Cut(next, "?")
	repo, ok := strings.CutSuffix(path, suffix)
	id, byID := strings.CutPrefix(repo, "repositories/")
	if !ok || repo != api && !(byID && allDigits(id)) {
		return false
	}
	q, err := url.ParseQuery(query)
	return err == nil && len(q["page"]) == 1 && q.Get("page") == strconv.Itoa(page) &&
		(!q.Has("per_page") || len(q["per_page"]) == 1 && q.Get("per_page") == "100")
}

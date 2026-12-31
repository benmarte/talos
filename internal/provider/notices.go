package provider

import (
	"context"
	"strings"

	"github.com/benmarte/talos/internal/azvcs"
	"github.com/benmarte/talos/internal/filevcs"
	"github.com/benmarte/talos/internal/ghvcs"
	"github.com/benmarte/talos/internal/glvcs"
	"github.com/benmarte/talos/internal/landing"
)

type noticesKey struct{}
type designReviewKey struct{}
type designSyncKey struct{}
type evidenceHeadKey struct{}

// WithEvidenceHead binds an attachment to the tested revision. The provider
// compares it with the live head immediately before publishing evidence.
func WithEvidenceHead(ctx context.Context, head string) context.Context {
	return context.WithValue(ctx, evidenceHeadKey{}, head)
}

// WithDesignSync authorizes the owner-gate synchronizer's issue note and
// label operations. It never authorizes PRs or other kinds of writes.
func WithDesignSync(ctx context.Context) context.Context {
	return context.WithValue(ctx, designSyncKey{}, true)
}

// WithNotices delivers successful provider diagnostics one line at a time,
// separately from stdout. Failed verbs carry their diagnostics in the error.
func WithNotices(ctx context.Context, notify func(string)) context.Context {
	return context.WithValue(ctx, noticesKey{}, notify)
}

// NoticeSink returns the installed diagnostic callback, or nil if the caller
// is not collecting notices. Board moves use the same sink as provider verbs.
func NoticeSink(ctx context.Context) func(string) {
	notify, _ := ctx.Value(noticesKey{}).(func(string))
	return notify
}

// WithDesignReview selects the view-issue --spec projection: "1" includes
// design review, "owner" also includes owner evidence, and "0" requests the
// plain spec. Other verbs keep the caller's original environment.
func WithDesignReview(ctx context.Context, mode string) context.Context {
	return context.WithValue(ctx, designReviewKey{}, mode)
}

func dispatch(ctx context.Context, a adapter, verb string, args []string, stdin []byte) ([]byte, error) {
	notify := NoticeSink(ctx)
	var merging bool
	if verb == "merge-pr" {
		_, merging = landing.SnapshotFrom(ctx)
	}
	if notify == nil && !merging {
		return a.Do(ctx, verb, args, stdin)
	}

	// Use only each adapter's redacted diagnostic channel. Landing owns the
	// branch-left warning when it recognizes it; don't print it a second time.
	report := func(text string) {
		for line := range strings.Lines(text) {
			line = strings.TrimSuffix(line, "\n")
			if merging && landing.ReportDiagnostic(ctx, line) {
				continue
			}
			if notify != nil {
				notify(line)
			}
		}
	}
	callCtx := ctx
	var diagnostics strings.Builder
	switch a.(type) {
	case *ghvcs.Adapter:
		callCtx = ghvcs.WithDiagnostics(ctx, &diagnostics)
	case *azvcs.Adapter:
		callCtx = azvcs.WithNotes(ctx, report)
	}
	out, err := a.Do(callCtx, verb, args, stdin)
	if err == nil {
		// Each Do gets its own adapter, so draining a queue never takes a
		// different call's notices. Azure delivered its notes directly.
		switch a := a.(type) {
		case *ghvcs.Adapter:
			report(diagnostics.String())
		case *glvcs.Adapter:
			for _, text := range a.TakeNotices() {
				report(text)
			}
		case *filevcs.Adapter:
			for _, text := range a.Notices() {
				report(text)
			}
		}
	}
	return out, err
}

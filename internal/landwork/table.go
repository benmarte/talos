package landwork

import (
	"bytes"
	"context"
	"errors"
	"strings"

	"github.com/benmarte/talos/internal/mergetable"
)

// Only ordinary blobs count. Never run a generator or follow a symlink from
// the pull request, even when the attribute file says to do so.
func (g git) tableBlob(ctx context.Context, rev, path string) (mode, id string, err error) {
	row, err := g.line(ctx, "ls-tree", rev, "--", path)
	if err != nil || row == "" {
		return "", "", err
	}
	fields := strings.Fields(row)
	if len(fields) != 4 || fields[3] != path || fields[1] != "blob" || !oid.MatchString(fields[2]) || fields[0] != "100644" && fields[0] != "100755" {
		return "", "", nil
	}
	return fields[0], fields[2], nil
}

func (g git) tableInputs(ctx context.Context, tree, base string) ([]byte, bool) {
	const generator = "tests/gen-config-table.py"
	_, id, err := g.tableBlob(ctx, tree, generator)
	if err != nil || id == "" {
		return nil, false
	}
	_, trusted, err := g.tableBlob(ctx, base, generator)
	if err != nil || id != trusted {
		return nil, false
	}
	_, defaults, err := g.tableBlob(ctx, tree, "scripts/pipeline-defaults.sh")
	if err != nil || defaults == "" {
		return nil, false
	}
	raw, err := g.run(ctx, nil, "cat-file", "blob", defaults)
	return raw, err == nil
}

func (g git) refreshTable(ctx context.Context, tree, base string) (string, error) {
	const name = "docs/reference.md"
	mode, id, err := g.tableBlob(ctx, tree, name)
	if err != nil || id == "" {
		return tree, err
	}
	doc, err := g.run(ctx, nil, "cat-file", "blob", id)
	if err != nil || !bytes.Contains(doc, []byte("config-table:start")) {
		return tree, err
	}
	defaults, ok := g.tableInputs(ctx, tree, base)
	if !ok {
		return tree, nil
	}
	text, err := mergetable.Refresh(doc, defaults)
	if err != nil || bytes.Equal(text, doc) {
		return tree, err
	}
	if markers.Match(text) {
		return "", errors.New("sync: conflicted reference documentation")
	}
	if _, err := g.line(ctx, "read-tree", tree); err != nil {
		return "", err
	}
	raw, err := g.run(ctx, text, "hash-object", "-w", "--stdin")
	if err != nil {
		return "", err
	}
	if _, err := g.line(ctx, "update-index", "--add", "--cacheinfo", mode, strings.TrimSpace(string(raw)), name); err != nil {
		return "", err
	}
	return g.line(ctx, "write-tree")
}

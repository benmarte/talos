package engine

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/benmarte/talos/internal/prompt"
)

// ls-tree -t emits each directory before its children. Split just the first
// tab: everything after it, up to the NUL, belongs to the path.
func (r *Repository) visitTree(ctx context.Context, commit string, visit func(mode, id, name string) error) error {
	data, err := r.git(ctx, "ls-tree", "-rtz", "--full-tree", commit, "--")
	if err != nil {
		return err
	}
	for rest := string(data); rest != ""; {
		row, tail, terminated := strings.Cut(rest, "\x00")
		header, name, _ := strings.Cut(row, "\t")
		mode, object, _ := strings.Cut(header, " ")
		_, id, _ := strings.Cut(object, " ")
		if !terminated || !gitPath(name) || !objectID.MatchString(id) {
			return errors.New("repository: malformed Git tree entry")
		}
		if err := visit(mode, id, name); err != nil {
			return err
		}
		rest = tail
	}
	return nil
}

func (r *Repository) Tree(ctx context.Context, rev string) ([]prompt.TreeEntry, error) {
	commit, err := r.commitArg(ctx, rev)
	if err != nil {
		return nil, err
	}
	var files []prompt.TreeEntry
	err = r.visitTree(ctx, commit, func(mode, id, name string) error {
		if mode != "040000" {
			files = append(files, prompt.TreeEntry{Mode: mode, Path: name})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return files, nil
}

// BaseTree pins the revision now, lists its tree once on first access, and
// reads only requested blobs. The supplied context governs those reads too.
func (r *Repository) BaseTree(ctx context.Context, rev string) (fs.FS, error) {
	id, err := r.Commit(ctx, rev)
	if err != nil {
		return nil, err
	}
	tree := &commitFS{ctx: ctx, repo: r}
	tree.index = sync.OnceValues(func() (map[string]*treeNode, error) {
		nodes := map[string]*treeNode{".": {name: ".", mode: fs.ModeDir | 0o555}}
		err := r.visitTree(ctx, id, func(mode, oid, name string) error {
			parent := nodes[path.Dir(name)]
			if parent == nil || !parent.IsDir() || nodes[name] != nil {
				return errors.New("repository: inconsistent Git tree")
			}
			n := &treeNode{tree: tree, name: path.Base(name), oid: oid}
			switch mode {
			case "040000":
				n.mode = fs.ModeDir | 0o555
			case "100644":
				n.mode = 0o444
			case "100755":
				n.mode = 0o555
			case "120000":
				n.mode = fs.ModeSymlink
			case "160000":
				n.mode = fs.ModeIrregular // gitlink: no traversal into another repository
			default:
				return errors.New("repository: invalid Git tree mode")
			}
			nodes[name] = n
			parent.children = append(parent.children, n)
			return nil
		})
		return nodes, err
	})
	return tree, nil
}

type commitFS struct {
	ctx   context.Context
	repo  *Repository
	index func() (map[string]*treeNode, error)
}

type treeNode struct {
	tree      *commitFS
	name, oid string
	mode      fs.FileMode
	children  []fs.DirEntry
}

func (n *treeNode) Name() string      { return n.name }
func (n *treeNode) IsDir() bool       { return n.mode.IsDir() }
func (n *treeNode) Type() fs.FileMode { return n.mode.Type() }

// Do not ask ls-tree for sizes: that would require opening every object just
// to walk the tree. A directory listing needs only names and modes.
func (n *treeNode) Info() (fs.FileInfo, error) {
	info := treeInfo{treeNode: n}
	if n.mode.IsRegular() || n.mode&fs.ModeSymlink != 0 {
		out, err := n.tree.repo.git(n.tree.ctx, "cat-file", "-s", n.oid)
		if err != nil {
			return nil, err
		}
		info.size, err = strconv.ParseInt(strings.TrimSuffix(string(out), "\n"), 10, 64)
		if err != nil {
			return nil, err
		}
	}
	return info, nil
}

type treeInfo struct {
	*treeNode
	size int64
}

func (i treeInfo) Size() int64        { return i.size }
func (i treeInfo) Mode() fs.FileMode  { return i.mode }
func (i treeInfo) ModTime() time.Time { return time.Time{} }
func (i treeInfo) Sys() any           { return nil }

func (t *commitFS) lookup(op, name string) (*treeNode, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: op, Path: name, Err: fs.ErrInvalid}
	}
	nodes, err := t.index()
	if err != nil {
		return nil, &fs.PathError{Op: op, Path: name, Err: err}
	}
	n := nodes[name]
	if n == nil {
		return nil, &fs.PathError{Op: op, Path: name, Err: fs.ErrNotExist}
	}
	return n, nil
}

func (t *commitFS) Stat(name string) (fs.FileInfo, error) {
	n, err := t.lookup("stat", name)
	if err != nil {
		return nil, err
	}
	return n.Info()
}

// Links are visible as such to Stat and WalkDir but never opened or followed.
func (t *commitFS) ReadFile(name string) ([]byte, error) {
	n, err := t.lookup("readfile", name)
	if err != nil {
		return nil, err
	}
	return t.readBlob(n, "readfile", name)
}

func (t *commitFS) readBlob(n *treeNode, op, name string) ([]byte, error) {
	if !n.mode.IsRegular() {
		return nil, &fs.PathError{Op: op, Path: name, Err: fs.ErrPermission}
	}
	data, err := t.repo.git(t.ctx, "cat-file", "blob", n.oid)
	if err != nil {
		return nil, &fs.PathError{Op: op, Path: name, Err: err}
	}
	return data, nil
}

func (t *commitFS) Open(name string) (fs.File, error) {
	n, err := t.lookup("open", name)
	if err != nil {
		return nil, err
	}
	f := &treeFile{info: treeInfo{treeNode: n}}
	if !n.IsDir() {
		data, err := t.readBlob(n, "open", name)
		if err != nil {
			return nil, err
		}
		f.info.size = int64(len(data))
		f.reader.Reset(data)
	}
	return f, nil
}

type treeFile struct {
	info   treeInfo
	reader bytes.Reader
	offset int
}

func (f *treeFile) Close() error {
	*f = treeFile{}
	return nil
}

func (f *treeFile) Stat() (fs.FileInfo, error) {
	if f.info.treeNode == nil {
		return nil, fs.ErrClosed
	}
	return f.info, nil
}

func (f *treeFile) Read(p []byte) (int, error) {
	if f.info.treeNode == nil {
		return 0, fs.ErrClosed
	}
	if f.info.IsDir() {
		return 0, fs.ErrInvalid
	}
	return f.reader.Read(p)
}

func (f *treeFile) ReadDir(n int) ([]fs.DirEntry, error) {
	if f.info.treeNode == nil {
		return nil, fs.ErrClosed
	}
	if !f.info.IsDir() {
		return nil, fs.ErrInvalid
	}
	entries := f.info.children[f.offset:]
	if n > 0 {
		if len(entries) == 0 {
			return nil, io.EOF
		}
		entries = entries[:min(n, len(entries))]
	}
	f.offset += len(entries)
	// fs.ReadDir sorts in place. Never expose the shared index to callers.
	return slices.Clone(entries), nil
}

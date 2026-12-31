package provider

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"strings"
	"syscall"
)

var errDesignLink = errors.New("symlink")

// Walk one component at a time. Root alone prevents escapes but permits
// symlinks within the tree. Pin each inspected directory before using it.
func designFolder(root *os.Root, path string, create bool) (*os.Root, error) {
	if !fs.ValidPath(path) {
		return nil, os.ErrInvalid
	}
	cur := root
	for part := range strings.SplitSeq(path, "/") {
		next, err := designChild(cur, part, create)
		if cur != root {
			cur.Close()
		}
		if err != nil {
			return nil, &os.PathError{Op: "open", Path: part, Err: err}
		}
		cur = next
	}
	return cur, nil
}

func designChild(parent *os.Root, name string, create bool) (*os.Root, error) {
	before, err := parent.Lstat(name)
	if create && errors.Is(err, os.ErrNotExist) {
		if err = parent.Mkdir(name, 0755); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		before, err = parent.Lstat(name)
	}
	if err != nil {
		return nil, err
	}
	if before.Mode()&os.ModeSymlink != 0 {
		return nil, errDesignLink
	}
	if !before.IsDir() {
		return nil, os.ErrInvalid
	}
	child, err := parent.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	after, err := child.Stat(".")
	if err != nil || !os.SameFile(before, after) {
		child.Close()
		return nil, os.ErrPermission
	}
	return child, nil
}

// A hard link would also let a write or the preview server reach a file
// outside the design and draft folders. Inspect before opening (no FIFOs),
// then recheck the open descriptor before truncating or reading anything.
func designRegular(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && info.Mode().IsRegular() && st.Nlink == 1
}

func designStat(dir *os.Root, name string) (os.FileInfo, error) {
	info, err := dir.Lstat(name)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, errDesignLink
	}
	if !designRegular(info) {
		return nil, os.ErrInvalid
	}
	return info, nil
}

func designFile(dir *os.Root, name string, flags int) (*os.File, error) {
	before, err := designStat(dir, name)
	if flags&os.O_CREATE != 0 && errors.Is(err, os.ErrNotExist) {
		flags |= os.O_EXCL
	} else if err != nil {
		return nil, err
	}
	file, err := dir.OpenFile(name, flags|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return nil, err
	}
	after, err := file.Stat()
	if err != nil || !designRegular(after) || before != nil && !os.SameFile(before, after) {
		file.Close()
		return nil, os.ErrPermission
	}
	return file, nil
}

func designOutput(dir *os.Root, name string) (*os.File, error) {
	file, err := designFile(dir, name, os.O_CREATE|os.O_WRONLY)
	if err != nil {
		return nil, err
	}
	if err = file.Truncate(0); err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

func designPublish(dir *os.Root, name string, src io.Reader, dry bool) error {
	if dry {
		_, err := designStat(dir, name)
		return err
	}
	file, err := designOutput(dir, name)
	if err != nil {
		return err
	}
	_, err = io.Copy(file, src)
	return errors.Join(err, file.Close())
}

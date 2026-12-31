package install

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
)

// Lock the directory itself: discovery, refusals and dry runs must leave no
// lock file, and a crash must release the lock without removing the journal.
func (o Options) lockInstallation() (*os.File, error) {
	if err := parentDir(o.Home, false); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	// previousProgram passes its lock as the first ExtraFile. Only reuse
	// a descriptor for this exact directory, and take the lock even then.
	// Do not let service managers or other children inherit the descriptor.
	if os.Args[0] == o.Executable+".previous" {
		var fd, home syscall.Stat_t
		if syscall.Fstat(3, &fd) == nil && syscall.Lstat(o.Home, &home) == nil &&
			home.Mode&syscall.S_IFMT == syscall.S_IFDIR && home.Dev == fd.Dev && home.Ino == fd.Ino {
			syscall.CloseOnExec(3)
			return lockInstallFile(os.NewFile(3, o.Home))
		}
	}
	return lockInstallDir(o.Home, !o.DryRun && !o.Rollback && !o.Undo)
}

// A missing home has no inode to lock. Hold its parent's lock while creating
// it, then lock the home before discovery, just like a caller that found it
// already present. Operations that don't need to create the home keep the
// nearest existing ancestor locked. Reopen after locking: another installer
// may have created the directory between the first open and the parent lock.
func lockInstallDir(path string, create bool) (*os.File, error) {
	flags := os.O_RDONLY | syscall.O_DIRECTORY | syscall.O_NOFOLLOW
	if runtime.GOOS == "darwin" && (path == "/tmp" || path == "/var") {
		flags &^= syscall.O_NOFOLLOW
	}
	f, err := os.OpenFile(path, flags, 0)
	if errors.Is(err, os.ErrNotExist) {
		parent, err := lockInstallDir(filepath.Dir(path), create)
		if err != nil {
			return nil, err
		}
		if create {
			if err := os.Mkdir(path, 0700); err != nil && !errors.Is(err, os.ErrExist) {
				parent.Close()
				return nil, err
			}
		}
		f, err = os.OpenFile(path, flags, 0)
		if !create && errors.Is(err, os.ErrNotExist) {
			return parent, nil
		}
		parent.Close()
		if err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	return lockInstallFile(f)
}

func lockInstallFile(f *os.File) (*os.File, error) {
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errors.New("another Talos install or rollback is already in progress")
		}
		return nil, err
	}
	return f, nil
}

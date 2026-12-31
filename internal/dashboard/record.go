package dashboard

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"syscall"
	"unicode/utf8"
)

const (
	uiLive  = "ui.json"
	uiBind  = "ui.bind.json"
	uiStop  = "ui.stopped"
	uiLimit = 4096
)

var uiToken = regexp.MustCompile(`^[0-9a-f]{16,128}$`)

// Only the bootstrap credential survives a restart. Old bookmarks predate
// writable and are never upgraded into write-capable credentials.
type uiRecord struct {
	Port       int    `json:"port"`
	Token      string `json:"token"`
	Writable   bool   `json:"writable"`
	Fixed      bool   `json:"fixed,omitempty"` // ui.bind.json: the port was chosen by number
	PID        int    `json:"pid,omitempty"`
	RemotePort int    `json:"remote_port,omitempty"`
}

func (r uiRecord) origin() string { return "http://127.0.0.1:" + strconv.Itoa(r.Port) }

func readUI(root *os.Root, name string) (uiRecord, os.FileInfo) {
	f, size, err := ownedFile(root, name, false)
	if err != nil {
		return uiRecord{}, nil
	}
	defer f.Close()
	if size <= 0 || size > uiLimit {
		return uiRecord{}, nil
	}
	// The publisher locks this inode before making it visible and holds it
	// until shutdown. A recycled PID or a copied record is not a live owner.
	if name == uiLive && syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) != syscall.EWOULDBLOCK {
		return uiRecord{}, nil
	}
	data := make([]byte, size+1)
	n, err := io.ReadFull(f, data)
	if int64(n) != size || err != io.ErrUnexpectedEOF || !utf8.Valid(data[:n]) {
		return uiRecord{}, nil
	}
	var r uiRecord
	fields := map[string]any{"port": &r.Port, "token": &r.Token, "writable": &r.Writable}
	if name == uiLive {
		fields["pid"], fields["remote_port"] = &r.PID, &r.RemotePort
	} else {
		fields["fixed"] = &r.Fixed
	}
	if !decodeFields(data[:n], fields) || r.Port < 1 || r.Port > 65535 || !uiToken.MatchString(r.Token) {
		return uiRecord{}, nil
	}
	if name == uiLive && (r.PID <= 0 || r.PID > 1<<31-1 ||
		fields["remote_port"] == nil && (r.RemotePort < 1 || r.RemotePort > 65535 || r.RemotePort == r.Port)) {
		return uiRecord{}, nil
	}
	info, err := f.Stat()
	if err != nil {
		return uiRecord{}, nil
	}
	current, err := root.Lstat(name)
	if err != nil || !os.SameFile(info, current) {
		return uiRecord{}, nil
	}
	return r, info
}

// StatusAddress never creates a home, waits for startup, or links a saved
// bookmark. A stop takes precedence even while the listener is draining.
func StatusAddress(home string) (origin, bootstrap string, stopped bool) {
	root, err := ownedDir(nil, fleetPath(home), true)
	if err != nil {
		return "", "", false
	}
	defer root.Close()
	if _, err := root.Lstat(uiStop); !errors.Is(err, os.ErrNotExist) {
		return "", "", err == nil
	}
	r, info := readUI(root, uiLive)
	if info == nil {
		return "", "", false
	}
	return r.origin(), r.Token, false
}

// Stage in the pinned, owner-controlled home. A stale record (even a
// symlink) is replaced, never opened for writing. Only ui.json stays open.
func (o *uiOwner) write(name string, payload any) error {
	tmp := "." + name + "." + token()
	f, err := o.root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer func() {
		if f != nil {
			f.Close()
		}
		if tmp != "" {
			o.root.Remove(tmp)
		}
	}()
	if err := f.Chmod(0600); err != nil {
		return err
	}
	if err := json.NewEncoder(f).Encode(payload); err != nil {
		return err
	}
	if name == uiLive {
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			return err
		}
	} else {
		err = f.Close()
		f = nil
		if err != nil {
			return err
		}
	}
	// Go 1.24 lacks Root.Rename. Recheck the pinned directory immediately
	// before the one operation that must use the absolute path.
	pinned, err := o.root.Stat(".")
	if err != nil {
		return err
	}
	current, err := os.Lstat(o.home)
	if err != nil || !os.SameFile(pinned, current) || !sameUser(current) || !laneDirMode(current, true) {
		return os.ErrPermission
	}
	if err := os.Rename(filepath.Join(o.home, tmp), filepath.Join(o.home, name)); err != nil {
		return err
	}
	tmp = ""
	if name == uiLive {
		o.published, f = f, nil
	}
	return nil
}

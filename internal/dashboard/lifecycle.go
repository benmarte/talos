package dashboard

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"syscall"
	"time"

	"github.com/benmarte/talos/internal/edge"
)

type uiOwner struct {
	home      string
	root      *os.Root
	lock      *os.File
	published *os.File
	record    uiRecord
	identity  os.FileInfo
	port      int
	bootstrap string
	writable  bool
	fixed     bool
	reuse     bool
	stopped   bool
}

const uiWait = 10 * time.Second

func acquireUI(ctx context.Context, home string, requested int, service bool) (*uiOwner, error) {
	if requested < 0 || requested > 65535 {
		return nil, errors.New("ui: invalid port")
	}
	ctx, cancel := context.WithTimeout(ctx, uiWait)
	defer cancel()
	o, err := claimUI(ctx, home, service, false)
	if err != nil || o.stopped || o.reuse {
		return o, err
	}
	if !service {
		if info, err := o.root.Lstat(uiStop); err == nil && info.IsDir() {
			o.close()
			return nil, errors.New("ui: ui.stopped is a directory")
		}
		if err := o.root.Remove(uiStop); err != nil && !errors.Is(err, os.ErrNotExist) {
			o.close()
			return nil, err
		}
	}
	o.record, _ = readUI(o.root, uiBind)
	o.port, o.writable, o.fixed = requested, o.record.Writable, requested != 0
	// Port 0 asks for an ephemeral listener. It may come back to the one it had,
	// never to a port that somebody chose by number or to the editor's own.
	if !o.fixed && !o.record.Fixed && o.record.Port != edge.EditorPort {
		o.port = o.record.Port
	}
	if o.port == o.record.Port {
		o.bootstrap = o.record.Token
	}
	return o, nil
}

// ui.lock guards the whole lifetime, including the gap before publication.
// Unlike the spawner's ui.start.lock it needs no expiry or PID handoff: a
// crashed process releases its flock, and no contender ever unlinks the inode.
func claimUI(ctx context.Context, home string, service, stopping bool) (*uiOwner, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	home = fleetPath(home)
	if home == "" {
		return nil, errors.New("ui: expected an absolute home directory")
	}
	if err := os.MkdirAll(home, 0700); err != nil {
		return nil, err
	}
	root, err := ownedDir(nil, home, true)
	if err != nil {
		return nil, err
	}
	o := &uiOwner{home: home, root: root}
	if err := o.claim(ctx, service, stopping); err != nil {
		o.close()
		return nil, err
	}
	return o, nil
}

func (o *uiOwner) claim(ctx context.Context, service, stopping bool) error {
	if service {
		if _, err := o.root.Lstat(uiStop); err == nil {
			o.stopped = true
			return nil
		}
	}
	var err error
	o.lock, err = o.root.OpenFile("ui.lock", os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if errors.Is(err, os.ErrExist) {
		o.lock, _, err = ownedFile(o.root, "ui.lock", false)
	}
	if err != nil {
		return err
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		lockErr := syscall.Flock(int(o.lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if lockErr != nil && lockErr != syscall.EWOULDBLOCK && lockErr != syscall.EINTR {
			return lockErr
		}
		// Check again after taking the lock. A service racing with an
		// explicit stop must not restart the server or undo the marker.
		_, err := o.root.Lstat(uiStop)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		marked := err == nil
		if service && marked {
			o.stopped = true
			return nil
		}
		r, info := readUI(o.root, uiLive)
		if info == nil && lockErr == nil {
			return nil
		}
		if info != nil && (!marked || stopping) {
			o.record, o.identity, o.reuse = r, info, true
			o.port, o.bootstrap, o.writable = r.Port, r.Token, r.Writable
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
}

func (o *uiOwner) publish(remotePort int) error {
	if o.reuse || o.stopped || o.published != nil || o.port <= 0 || o.port > 65535 || remotePort < 0 || remotePort > 65535 || remotePort == o.port {
		return errors.New("ui: invalid listener publication")
	}
	// The listener may have fallen back to an ephemeral port. Never carry
	// a bookmark to a different origin or across a change of privilege.
	if o.bootstrap == "" || o.bootstrap == o.record.Token && (o.port != o.record.Port || o.writable != o.record.Writable) {
		o.bootstrap = token()
	}
	r := uiRecord{Port: o.port, Token: o.bootstrap, Writable: o.writable, Fixed: o.fixed}
	if err := o.write(uiBind, r); err != nil {
		return err
	}
	r.PID, r.RemotePort, r.Fixed = os.Getpid(), remotePort, false
	if err := o.write(uiLive, r); err != nil {
		return err
	}
	o.record = r
	return nil
}

func (o *uiOwner) close() {
	if o.published != nil {
		info, err := o.published.Stat()
		if r, current := readUI(o.root, uiLive); err == nil && current != nil && os.SameFile(info, current) && r == o.record {
			o.root.Remove(uiLive)
		}
		o.published.Close()
	}
	if o.lock != nil {
		o.lock.Close()
	}
	o.root.Close()
}

func (o *uiOwner) markStopped() error {
	return o.write(uiStop, struct {
		Stopped int64 `json:"stopped"`
	}{time.Now().Unix()})
}

func (o *uiOwner) stillRunning() bool {
	r, info := readUI(o.root, uiLive)
	return info != nil && os.SameFile(info, o.identity) && r == o.record
}

// StopUI persists an explicit stop even if there is no listener. Never
// signal a PID, follow a redirect, use a proxy, or print a credential.
func StopUI(ctx context.Context, home string, out io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, uiWait)
	defer cancel()
	o, err := claimUI(ctx, home, false, true)
	if err != nil {
		return err
	}
	defer o.close()
	if err := o.markStopped(); err != nil {
		return err
	}
	if !o.reuse {
		_, err := fmt.Fprintln(out, "ui: not running")
		return err
	}
	var dialer net.Dialer
	if err := o.shutdown(ctx, dialer.DialContext); err != nil {
		return err
	}
	for o.stillRunning() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
	_, err = fmt.Fprintln(out, "ui: stopped")
	return err
}

func (o *uiOwner) shutdown(ctx context.Context, dial func(context.Context, string, string) (net.Conn, error)) error {
	transport := http.Transport{
		DisableKeepAlives:      true,
		MaxResponseHeaderBytes: 8 << 10,
		DialContext: func(_ context.Context, network, addr string) (net.Conn, error) {
			// Transport may detach a dial from the request deadline. This
			// one-shot connection is useful only while StopUI is waiting.
			conn, err := dial(ctx, network, addr)
			// Recheck after connecting, before writing any credentials: a
			// successor may have taken this port since we read ui.json.
			if err == nil && !o.stillRunning() {
				conn.Close()
				return nil, errors.New("ui: owner changed")
			}
			return conn, err
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.record.origin()+"/shutdown", nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Talos-Token", o.bootstrap)
	resp, err := transport.RoundTrip(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("ui: dashboard did not answer shutdown")
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("ui: shutdown refused (HTTP %d)", resp.StatusCode)
	}
	return nil
}

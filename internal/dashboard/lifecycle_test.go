package dashboard

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func startUIOwner(t *testing.T, home string, port int) *uiOwner {
	t.Helper()
	o, err := acquireUI(t.Context(), home, port, false)
	if err != nil {
		t.Fatal(err)
	}
	if o.stopped || o.reuse {
		t.Fatal("expected a new listener")
	}
	return o
}

func TestUIClaimCancellationAndReuse(t *testing.T) {
	home := t.TempDir()
	first := startUIOwner(t, home, 7101)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := acquireUI(ctx, home, 7102, false); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("a second start bypassed an in-flight owner:", err)
	}
	first.close() // failed start: the lock inode remains, but no lease
	o := startUIOwner(t, home, 7102)
	defer o.close()
	o.writable = true
	if err := o.publish(0); err != nil {
		t.Fatal(err)
	}
	next, err := acquireUI(t.Context(), home, 7200, false)
	if err != nil {
		t.Fatal(err)
	}
	if !next.reuse || next.port != 7102 || next.bootstrap != o.bootstrap || !next.writable {
		t.Fatal("second invocation did not discover the existing server")
	}
	next.close()
	if origin, secret, _ := StatusAddress(home); origin == "" || secret != o.bootstrap {
		t.Fatal("reusing a listener removed its publication")
	}
}

func TestUIStopWithoutServerAndManualOverride(t *testing.T) {
	home := filepath.Join(t.TempDir(), "home")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := StopUI(ctx, home, io.Discard); !errors.Is(err, context.Canceled) {
		t.Fatal("stop ignored cancellation:", err)
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatal("cancelled operation touched home")
	}
	var out strings.Builder
	if err := StopUI(t.Context(), home, &out); err != nil || out.String() != "ui: not running\n" {
		t.Fatal("unexpected offline stop:", err, out.String())
	}
	if info, err := os.Stat(filepath.Join(home, uiStop)); err != nil || info.Mode() != 0600 {
		t.Fatal("stop marker missing or public")
	}
	service, err := acquireUI(t.Context(), home, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	if !service.stopped || service.reuse {
		t.Fatal("service ignored explicit stop")
	}
	service.close()
	if origin, secret, stopped := StatusAddress(home); !stopped || origin != "" || secret != "" {
		t.Fatal("service erased stop state")
	}
	o := startUIOwner(t, home, 7110)
	defer o.close()
	if err := o.publish(0); err != nil {
		t.Fatal(err)
	}
	if origin, _, stopped := StatusAddress(home); stopped || origin == "" {
		t.Fatal("manual startup failed to undo explicit stop")
	}
	if err := o.markStopped(); err != nil {
		t.Fatal(err)
	}
	if origin, secret, stopped := StatusAddress(home); !stopped || origin != "" || secret != "" {
		t.Fatal("advertised a draining listener")
	}
}

func TestUIShutdownRejectsRedirect(t *testing.T) {
	home := t.TempDir()
	o := startUIOwner(t, home, 7373)
	defer o.close()
	if err := o.publish(7374); err != nil {
		t.Fatal(err)
	}
	client, err := claimUI(t.Context(), home, false, true)
	if err != nil {
		t.Fatal(err)
	}
	defer client.close()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	local, server := net.Pipe()
	defer server.Close()
	defer local.Close()
	seen := make(chan bool, 1)
	go func() {
		req, err := http.ReadRequest(bufio.NewReader(server))
		if err != nil {
			seen <- false
			return
		}
		req.Body.Close()
		tokens := req.Header.Values("X-Talos-Token")
		seen <- req.Host == "127.0.0.1:7373" && req.Method == "POST" && req.RequestURI == "/shutdown" &&
			len(tokens) == 1 && tokens[0] == o.bootstrap && req.Header.Get("Cookie") == "" &&
			req.Header.Get("Origin") == "" && req.ContentLength == 0
		fmt.Fprint(server, "HTTP/1.1 307 Redirect\r\nLocation: http://127.0.0.1:7374/\r\nContent-Length: 0\r\n\r\n")
	}()
	err = client.shutdown(ctx, func(_ context.Context, _, addr string) (net.Conn, error) {
		if addr != "127.0.0.1:7373" {
			return nil, errors.New("unexpected shutdown target")
		}
		return local, nil
	})
	if err == nil || !strings.Contains(err.Error(), "307") || strings.Contains(err.Error(), o.bootstrap) {
		t.Fatal("shutdown followed a redirect, accepted it, or leaked the credential")
	}
	if !<-seen {
		t.Fatal("wrong local shutdown request")
	}
}

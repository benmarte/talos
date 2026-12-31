package dashboard

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func shortPatience(t *testing.T, limit time.Duration) {
	old := pageLimit
	pageLimit = limit
	t.Cleanup(func() { pageLimit = old })
}

func TestAPageAnswersInTime(t *testing.T) {
	shortPatience(t, 50*time.Millisecond)
	d := &dashboard{host: "127.0.0.1:1", session: "s"}
	release := make(chan struct{})
	stuck := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Set-Cookie", "late=1")
		<-release
		w.Write([]byte("private words"))
	}
	ask := func(kind string, serve http.HandlerFunc, accept string) *httptest.ResponseRecorder {
		w, r := httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil)
		r.Header.Set("Accept", accept)
		start := time.Now()
		d.inTime(kind, w, r, serve)
		if time.Since(start) > 5*time.Second {
			t.Error("no answer in time")
		}
		return w
	}
	for range maxHeld { // each one is held up behind its answer
		if w := ask("visitor", stuck, "text/html"); w.Code != 503 || strings.Contains(w.Body.String(), "macOS") || w.Header().Get("Set-Cookie") != "" || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%d %v", w.Code, w.Header())
		}
	}
	// The next of that kind is refused at once, and the others are not.
	called := false
	if w := ask("visitor", func(http.ResponseWriter, *http.Request) { called = true }, "*/*"); w.Code != 503 || called || w.Body.String() != "service unavailable\n" {
		t.Errorf("one more: %d %v", w.Code, called)
	}
	if w := ask("operator", stuck, "text/html"); w.Code != 503 || !strings.Contains(w.Body.String(), "Files and Folders") {
		t.Errorf("the operator: %d", w.Code)
	}
	if w := ask("account", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-A", "b")
		w.WriteHeader(404)
		w.Write([]byte("x"))
	}, ""); w.Code != 404 || w.Header().Get("X-A") != "b" || w.Body.String() != "x" {
		t.Errorf("%d", w.Code)
	}
	close(release)
	until := time.Now().Add(5 * time.Second)
	for ask("visitor", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }, "").Code != 204 {
		if time.Now().After(until) {
			t.Fatal("what was held up is not let go")
		}
		time.Sleep(time.Millisecond)
	}
	defer func() {
		if recover() != http.ErrAbortHandler {
			t.Error("a panic is swallowed or ends the program")
		}
	}()
	ask("account", func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }, "")
}

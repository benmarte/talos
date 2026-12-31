package mission

import (
	"path/filepath"
	"syscall"
	"testing"
)

// The kernel tells of every open of a run's log. Drawing any page makes none.
func TestLogsAreNotOpened(t *testing.T) {
	o := everything(t)
	fd, err := syscall.InotifyInit1(syscall.IN_NONBLOCK | syscall.IN_CLOEXEC)
	if err != nil {
		t.Skip(err)
	}
	defer syscall.Close(fd)
	logs, _ := filepath.Glob(filepath.Join(o.Home, "run-control", "*", "log"))
	if len(logs) != 16 {
		t.Fatalf("%d logs", len(logs))
	}
	for _, path := range logs {
		if _, err := syscall.InotifyAddWatch(fd, path, syscall.IN_OPEN|syscall.IN_ACCESS); err != nil {
			t.Fatal(err)
		}
	}
	buf := make([]byte, 4096)
	for _, writable := range []bool{true, false} {
		o.Writable = writable
		o.Entries = map[string]Entry{o.Only: {Root: o.Root}}
		Build(t.Context(), o).Dashboard()
		fleet := o
		fleet.Only = ""
		Build(t.Context(), fleet).Fleet("")
	}
	if n, err := syscall.Read(fd, buf); err != syscall.EAGAIN {
		t.Fatalf("a page opened a log: %d bytes of news, %v", n, err)
	}
	if fd, err := syscall.Open(logs[0], syscall.O_RDONLY, 0); err == nil { // the watch works
		syscall.Close(fd)
	}
	if n, _ := syscall.Read(fd, buf); n <= 0 {
		t.Fatal("the watch says nothing")
	}
}

//go:build linux

package control

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// sysPidfdOpen has this number on every Linux architecture but MIPS and Alpha,
// where it is no call at all and the watch is refused.
const sysPidfdOpen = 434

// processWatch waits for the exit of one process, bound to that process and not to
// its number, and for a byte on the interrupt channel.
type processWatch struct {
	process int // the pidfd
	alone   int // an epoll set of the pidfd
	both    int // the same with the channel, or alone
}

func newPoll(fds ...int) (int, error) {
	set, err := syscall.EpollCreate1(syscall.EPOLL_CLOEXEC)
	if err != nil {
		return -1, os.NewSyscallError("epoll_create1", err)
	}
	for _, fd := range fds {
		event := syscall.EpollEvent{Events: syscall.EPOLLIN, Fd: int32(fd)}
		if err := syscall.EpollCtl(set, syscall.EPOLL_CTL_ADD, fd, &event); err != nil {
			syscall.Close(set)
			return -1, os.NewSyscallError("epoll_ctl", err)
		}
	}
	return set, nil
}

// watchProcess starts to watch <pid>. <channel> is -1 when there is none.
func watchProcess(pid, channel int) (*processWatch, error) {
	fd, _, errno := syscall.Syscall(sysPidfdOpen, uintptr(pid), 0, 0) // close-on-exec by itself
	if errno != 0 {
		return nil, os.NewSyscallError("pidfd_open", errno)
	}
	w := &processWatch{process: int(fd)}
	var err error
	if w.alone, err = newPoll(w.process); err != nil {
		syscall.Close(w.process)
		return nil, err
	}
	w.both = w.alone
	if channel >= 0 {
		if w.both, err = newPoll(w.process, channel); err != nil {
			syscall.Close(w.alone)
			syscall.Close(w.process)
			return nil, err
		}
	}
	return w, nil
}

// wait sleeps until the process has exited (true), the time is up, or, with
// <interrupt>, the channel holds something (false). A negative time is for ever.
func (w *processWatch) wait(interrupt bool, timeout time.Duration) (bool, error) {
	set := w.alone
	if interrupt {
		set = w.both
	}
	deadline := time.Now().Add(timeout)
	events := make([]syscall.EpollEvent, 2)
	for {
		left := -1
		if timeout >= 0 {
			rest := time.Until(deadline)
			if rest < 0 {
				rest = 0
			}
			left = int((rest + time.Millisecond - 1) / time.Millisecond)
		}
		n, err := syscall.EpollWait(set, events, left)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return false, os.NewSyscallError("epoll_wait", err)
		}
		for _, event := range events[:n] {
			if int(event.Fd) == w.process {
				return true, nil
			}
		}
		return false, nil
	}
}

func (w *processWatch) close() {
	if w.both != w.alone {
		syscall.Close(w.both)
	}
	syscall.Close(w.alone)
	syscall.Close(w.process)
}

func sessionID() (int, error) {
	session, _, errno := syscall.RawSyscall(syscall.SYS_GETSID, 0, 0, 0)
	if errno != 0 {
		return 0, os.NewSyscallError("getsid", errno)
	}
	return int(session), nil
}

// redirect makes <to> another name of <from>.
func redirect(from, to int) error {
	return os.NewSyscallError("dup3", syscall.Dup3(from, to, 0))
}

// processSpace names the space that process numbers belong to on this host.
func processSpace() string {
	space, err := os.Readlink("/proc/self/ns/pid")
	if err != nil {
		return ""
	}
	return space
}

func bootID() string {
	data, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// readProcess reads /proc/<pid>/stat. The name in it can hold spaces and brackets,
// so the fields are counted from its last bracket.
func readProcess(pid int, boot string) (process, error) {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return process{}, err
	}
	words := strings.Fields(string(data[bytes.LastIndexByte(data, ')')+1:]))
	if len(words) < 20 {
		return process{}, errors.New("unreadable process state")
	}
	parent, err := strconv.Atoi(words[1])
	if err != nil {
		return process{}, err
	}
	group, err := strconv.Atoi(words[2])
	if err != nil {
		return process{}, err
	}
	found := process{PID: pid, PPID: parent, PGID: group, Zombie: words[0] == "Z" || words[0] == "X"}
	if boot != "" {
		found.Birth, found.StageBirth = boot+"-"+words[19], boot+"/"+words[19]
	}
	return found, nil
}

// inspectProcess reads one process. false: it is gone, or a zombie. Without /proc
// it can only be asked whether the number is in use, and its birth stays empty.
func inspectProcess(pid int) (process, bool) {
	found, err := readProcess(pid, bootID())
	if err == nil {
		return found, !found.Zombie
	}
	if _, self := os.Stat("/proc/self/stat"); self == nil && errors.Is(err, fs.ErrNotExist) {
		return process{}, false
	}
	return process{PID: pid}, syscall.Kill(pid, 0) != syscall.ESRCH
}

func groupMembers(group int) ([]process, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		return nil, err
	}
	boot := bootID()
	var found []process
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		if one, err := readProcess(pid, boot); err == nil && one.PGID == group {
			found = append(found, one)
		}
	}
	return found, nil
}

func commandLine(pid int) string {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(strings.ReplaceAll(string(data), "\x00", " "))
}

func processDir(pid int) string {
	dir, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/cwd")
	if err != nil {
		return ""
	}
	return dir
}

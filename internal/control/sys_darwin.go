//go:build darwin

package control

import (
	"errors"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// processWatch waits for the exit of one process, bound to that process and not to
// its number, and for a byte on the interrupt channel.
type processWatch struct {
	queue  int
	exited bool // the kernel tells it once
}

// watchProcess starts to watch <pid>. <channel> is -1 when there is none.
func watchProcess(pid, channel int) (*processWatch, error) {
	queue, err := syscall.Kqueue()
	if err != nil {
		return nil, os.NewSyscallError("kqueue", err)
	}
	syscall.CloseOnExec(queue)
	changes := make([]syscall.Kevent_t, 1, 2)
	syscall.SetKevent(&changes[0], pid, syscall.EVFILT_PROC, syscall.EV_ADD)
	changes[0].Fflags = syscall.NOTE_EXIT
	if channel >= 0 {
		var event syscall.Kevent_t
		syscall.SetKevent(&event, channel, syscall.EVFILT_READ, syscall.EV_ADD|syscall.EV_ONESHOT)
		changes = append(changes, event)
	}
	if _, err := syscall.Kevent(queue, changes, nil, nil); err != nil {
		syscall.Close(queue)
		return nil, os.NewSyscallError("kevent", err)
	}
	return &processWatch{queue: queue}, nil
}

// wait sleeps until the process has exited (true), the time is up, or, with
// <interrupt>, the channel holds something (false). A negative time is for ever.
func (w *processWatch) wait(interrupt bool, timeout time.Duration) (bool, error) {
	deadline := time.Now().Add(timeout)
	events := make([]syscall.Kevent_t, 2)
	for !w.exited {
		var limit *syscall.Timespec
		if timeout >= 0 {
			rest := time.Until(deadline)
			if rest < 0 {
				rest = 0
			}
			left := syscall.NsecToTimespec(rest.Nanoseconds())
			limit = &left
		}
		n, err := syscall.Kevent(w.queue, nil, events, limit)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return false, os.NewSyscallError("kevent", err)
		}
		for _, event := range events[:n] {
			if event.Filter == syscall.EVFILT_PROC {
				w.exited = true
			}
		}
		if interrupt || n == 0 {
			break
		}
	}
	return w.exited, nil
}

func (w *processWatch) close() { syscall.Close(w.queue) }

func sessionID() (int, error) {
	session, err := syscall.Getsid(0)
	return session, os.NewSyscallError("getsid", err)
}

// redirect makes <to> another name of <from>.
func redirect(from, to int) error {
	return os.NewSyscallError("dup2", syscall.Dup2(from, to))
}

// processSpace names the space that process numbers belong to on this host.
func processSpace() string { return "darwin" }

var notWord = regexp.MustCompile(`[^0-9A-Za-z]+`)

// processes reads the system's process table. macOS has no file for it, and the
// ps that comes with it is what v0.29.0 asks too. ps itself is left out.
func processes(selection ...string) ([]process, error) {
	args := append([]string{"-o", "pid=,pgid=,ppid=,stat=,lstart="}, selection...)
	cmd := exec.Command("/bin/ps", args...)
	cmd.Env = append(os.Environ(), "LC_ALL=C", "TZ=UTC0")
	out, err := cmd.Output()
	var status *exec.ExitError
	if err != nil && !(errors.As(err, &status) && status.ExitCode() == 1) { // 1: no such process
		return nil, err
	}
	var found []process
	for _, row := range strings.Split(string(out), "\n") {
		words := strings.Fields(row)
		if len(words) < 9 {
			continue
		}
		var numbers [3]int
		good := true
		for i := range numbers {
			number, err := strconv.Atoi(words[i])
			numbers[i], good = number, good && err == nil
		}
		if !good || (cmd.Process != nil && numbers[0] == cmd.Process.Pid) {
			continue
		}
		start := strings.Join(words[4:], "_")
		found = append(found, process{PID: numbers[0], PGID: numbers[1], PPID: numbers[2],
			Zombie: strings.HasPrefix(words[3], "Z"), Birth: notWord.ReplaceAllString(start, "-"), StageBirth: start})
	}
	return found, nil
}

// inspectProcess reads one process. false: it is gone, or a zombie. When ps cannot
// tell, the number is only asked for being in use, and the birth stays empty.
func inspectProcess(pid int) (process, bool) {
	rows, err := processes("-p", strconv.Itoa(pid))
	if err == nil {
		for _, one := range rows {
			if one.PID == pid {
				return one, !one.Zombie
			}
		}
		return process{}, false
	}
	return process{PID: pid}, syscall.Kill(pid, 0) != syscall.ESRCH
}

func groupMembers(group int) ([]process, error) {
	rows, err := processes("-ax")
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, errors.New("ps listed no process")
	}
	var found []process
	for _, one := range rows {
		if one.PGID == group {
			found = append(found, one)
		}
	}
	return found, nil
}

func commandLine(pid int) string {
	out, err := exec.Command("/bin/ps", "-ww", "-o", "command=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func processDir(pid int) string {
	out, err := exec.Command("/usr/sbin/lsof", "-a", "-p", strconv.Itoa(pid), "-d", "cwd", "-Fn").Output()
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(out), "\n") {
		if dir, ok := strings.CutPrefix(line, "n"); ok {
			return dir
		}
	}
	return ""
}

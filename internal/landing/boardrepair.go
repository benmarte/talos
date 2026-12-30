package landing

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// A board move that fails after a confirmed merge is not critical work: it does
// not keep the landing's receipt, which would hold the base and refuse every
// following merge (#1755). Its repair is kept beside the receipt, one file per
// issue holding "<status> <tries>", and RepairBoards retries it from the
// housekeeping that starts every run, a bounded number of times. The move
// itself is idempotent: the board answers a card already in its column with no
// write. A repair that runs out of tries is renamed, never deleted unseen.

// BoardRepairTries bounds the housekeeping tries of one deferred board move.
const BoardRepairTries = 3

func (p statePaths) boardRepair(issue int) string {
	return besideRecord(p, "board") + "-" + strconv.Itoa(issue)
}

// The original board step (including its retry reservations) belongs to the
// first destination. Only a part-of move started before a later closure needs
// a separate Done step. Older receipts with a board step after closed already
// acknowledge Done and must not send it again.
func (r *Record) boardStep(issue int) Step {
	if r.Has(issue, StepPartOf) && r.Has(issue, StepClosed) {
		prefix := "," + strconv.Itoa(issue) + "."
		before, _, _ := strings.Cut(r.Steps+",", prefix+string(StepClosed)+",")
		if strings.Contains(before, prefix+string(StepBoard)) {
			return stepBoardDone
		}
	}
	return StepBoard
}

// keepBoardRepair stores a board move for later, under the base lock. Retries
// of the same move keep their budget; a new destination replaces the old one.
func keepBoardRepair(p statePaths, lock *fileLock, issue int, status string) error {
	if !lock.held() || status == "" || strings.ContainsAny(status, "\n\r") {
		return errRecordMoved
	}
	path := p.boardRepair(issue)
	if !absent(path) {
		old, _, err := readBoardRepair(path)
		if err != nil || old == status {
			return err
		}
	}
	return writeBoardRepair(path, status, 0)
}

// An acknowledged move supersedes any queued move for the same issue.
func forgetBoardRepair(p statePaths, lock *fileLock, issue int) error {
	path := p.boardRepair(issue)
	if absent(path) {
		return nil
	}
	if !lock.held() {
		return errRecordMoved
	}
	if _, _, err := readBoardRepair(path); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	return syncDir(filepath.Dir(path))
}

func writeBoardRepair(path, status string, tries int) error {
	tmp, err := writeTemp(path, status+"\t"+strconv.Itoa(tries)+"\n")
	if err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return syncDir(filepath.Dir(path))
}

func readBoardRepair(path string) (status string, tries int, err error) {
	if fi, err := os.Lstat(path); err != nil || !fi.Mode().IsRegular() {
		return "", 0, errors.New("unreadable board repair")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", 0, err
	}
	status, count, ok := strings.Cut(strings.TrimSuffix(string(data), "\n"), "\t")
	if tries, err = strconv.Atoi(count); !ok || err != nil || status == "" || tries < 0 || strings.ContainsAny(status, "\n\r") {
		return "", 0, errors.New("unreadable board repair")
	}
	return status, tries, nil
}

// BoardRepairState says what became of one deferred board move.
type BoardRepairState string

const (
	BoardMoved      BoardRepairState = "moved"      // the board shows it now
	BoardPending    BoardRepairState = "pending"    // still to do; tries are left
	BoardExhausted  BoardRepairState = "exhausted"  // no try left; kept as <file>.exhausted
	BoardUnreadable BoardRepairState = "unreadable" // the entry is kept as it is
)

// BoardRepair is one deferred board move as housekeeping found it.
type BoardRepair struct {
	Issue  int
	Status string
	Tries  int
	State  BoardRepairState
}

// RepairBoards retries the deferred board moves of this base. It takes a lock
// of its own, never the base lock, so it never blocks a landing; when another
// run is repairing, it leaves the moves to that run. Each try is counted
// before it is made, so a crash spends it.
func (s *Service) RepairBoards(ctx context.Context) ([]BoardRepair, error) {
	base, err := s.base(ctx)
	if err != nil {
		return nil, err
	}
	p, err := s.paths(ctx, base)
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(p.record)
	prefix := strings.TrimSuffix(filepath.Base(p.boardRepair(0)), "0")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var found []BoardRepair
	var lock *fileLock
	b := bookkeeping{s: s}
	for _, entry := range entries {
		id, ok := strings.CutPrefix(entry.Name(), prefix)
		if !ok || !numberRE.MatchString(id) {
			continue
		}
		if lock == nil {
			l, err := acquireLock(ctx, p.baseLock+"-board", 0)
			if errors.Is(err, errLockTimeout) {
				return nil, nil
			}
			if err != nil {
				return nil, err
			}
			lock = l
			defer lock.release()
		}
		n, _ := strconv.Atoi(id)
		path := filepath.Join(dir, entry.Name())
		status, tries, err := readBoardRepair(path)
		if err != nil {
			found = append(found, BoardRepair{Issue: n, State: BoardUnreadable})
			continue
		}
		// Recovery owns a pending issue's destination and must settle its
		// comment barrier and reopen checks before housekeeping can act.
		if !absent(p.record) {
			rec, err := readRecord(p.record)
			if err != nil || rec.Names(n) {
				continue
			}
		}
		if s.cfg.github() {
			state := b.state(ctx, n, true)
			switch {
			case state == issueUnknown:
				found = append(found, BoardRepair{Issue: n, Status: status, Tries: tries, State: BoardUnreadable})
				continue
			case state == issueReady || state == issueOpen && status == "Done":
				// A requeue or reopen invalidates the old landing's move.
				if err := forgetBoardRepair(p, lock, n); err != nil {
					return found, err
				}
				continue
			case state == issueClosed && status == "In progress":
				status, tries = "Done", 0
			}
		}
		one := BoardRepair{Issue: n, Status: status, Tries: tries + 1}
		if err := writeBoardRepair(path, status, one.Tries); err != nil {
			return found, fmt.Errorf("board repair of issue %d: %w", n, err)
		}
		switch {
		case s.opt.Workspace.MoveBoard(ctx, n, status) == nil:
			one.State = BoardMoved
			if err := os.Remove(path); err != nil {
				return found, err
			}
		case one.Tries >= BoardRepairTries:
			one.State = BoardExhausted
			if err := os.Rename(path, path+".exhausted"); err != nil {
				return found, err
			}
		default:
			one.State = BoardPending
		}
		found = append(found, one)
		if err := ctx.Err(); err != nil {
			return found, err
		}
	}
	if lock != nil {
		_ = syncDir(dir)
	}
	return found, nil
}

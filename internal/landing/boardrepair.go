package landing

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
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

// A board send and its outbox have separate locks. Landing never waits for a
// provider call: a busy sender means defer the new destination. Only local
// file operations run under the short entry lock, shared by both writers.
func boardEntryLock(ctx context.Context, path string) (*fileLock, error) {
	return acquireLock(ctx, path+"-entry", time.Second)
}

// moveBoard either sends a landing's move or hands it to housekeeping. Take
// the entry lock before trying the sender so an in-flight repair cannot
// finish between observing contention and joining that exact attempt.
func (b *bookkeeping) moveBoard(ctx context.Context, issue int, status string) (moved, deferred bool) {
	path := b.lock.paths.boardRepair(issue)
	guard, err := boardEntryLock(context.WithoutCancel(ctx), path)
	if err != nil {
		return false, false
	}
	sender, err := acquireLock(ctx, path, 0)
	if err != nil {
		defer guard.release()
		return false, b.manual == nil && b.updateBoardRepair(path, status, errors.Is(err, errLockTimeout)) == nil
	}
	guard.release()
	defer sender.release()
	if b.s.opt.Workspace.MoveBoard(ctx, issue, status) != nil {
		return false, b.manual == nil && b.setBoardRepair(ctx, issue, status) == nil
	}
	// A confirmed manual move supersedes older repairs too, but a failed
	// manual move still gets no retry budget.
	if b.setBoardRepair(ctx, issue, "") != nil {
		b.warn("board-repair-unread", issue)
	}
	return true, false
}

// setBoardRepair queues a move or retires the current entry for an empty status.
func (b *bookkeeping) setBoardRepair(ctx context.Context, issue int, status string) error {
	path := b.lock.paths.boardRepair(issue)
	// A canceled provider call must not prevent the bounded local handoff.
	guard, err := boardEntryLock(context.WithoutCancel(ctx), path)
	if err != nil {
		return err
	}
	defer guard.release()
	return b.updateBoardRepair(path, status, false)
}

// Called under the entry lock. A matching in-flight send owns its completion
// and retry budget. Otherwise replace the generation, even for the same
// destination, to invalidate a stale issue read before a repair was reserved.
func (b *bookkeeping) updateBoardRepair(path, status string, inFlight bool) error {
	if !b.lock.held() || strings.ContainsAny(status, "\n\r") {
		return errRecordMoved
	}
	tries := 0
	if !absent(path) {
		old, err := openBoardRepair(path)
		if err != nil {
			return err
		}
		old.file.Close()
		if old.status == status {
			if inFlight {
				return nil
			}
			tries = old.tries
		}
		if status == "" {
			return removeBoardRepair(path)
		}
	}
	if status == "" {
		return nil
	}
	return writeBoardRepair(path, status, tries)
}

func removeBoardRepair(path string) error {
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

// Repairs are always replaced by rename. Keep the file open across provider
// calls so even unlink followed by inode reuse cannot identify a newer entry
// as the generation we observed.
type boardEntry struct {
	file   *os.File
	status string
	tries  int
}

func (e boardEntry) current(path string) bool {
	seen, err := e.file.Stat()
	if err != nil {
		return false
	}
	now, err := os.Lstat(path)
	return err == nil && os.SameFile(seen, now)
}

func openBoardRepair(path string) (boardEntry, error) {
	if fi, err := os.Lstat(path); err != nil || !fi.Mode().IsRegular() {
		return boardEntry{}, errors.New("unreadable board repair")
	}
	f, err := os.Open(path)
	if err != nil {
		return boardEntry{}, err
	}
	data, err := io.ReadAll(f)
	if err != nil {
		f.Close()
		return boardEntry{}, err
	}
	status, count, ok := strings.Cut(strings.TrimSuffix(string(data), "\n"), "\t")
	tries, err := strconv.Atoi(count)
	if err != nil || !ok || status == "" || tries < 0 || strings.ContainsAny(status, "\n\r") {
		f.Close()
		return boardEntry{}, errors.New("unreadable board repair")
	}
	return boardEntry{file: f, status: status, tries: tries}, nil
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
		n, err := strconv.Atoi(id)
		if err != nil {
			continue
		}
		one, err := s.repairBoard(ctx, p, n)
		if err != nil {
			return found, fmt.Errorf("board repair of issue %d: %w", n, err)
		}
		if one.State != "" {
			found = append(found, one)
		}
		if err := ctx.Err(); err != nil {
			return found, err
		}
	}
	return found, nil
}

// reserve checks the observation under the entry lock before retiring it or
// charging an attempt. A replacement or a new landing owns the next move.
func (e boardEntry) reserve(ctx context.Context, p statePaths, one *BoardRepair, retire bool) (boardEntry, *fileLock, error) {
	path := p.boardRepair(one.Issue)
	guard, err := boardEntryLock(ctx, path)
	if err != nil {
		return boardEntry{}, nil, err
	}
	defer guard.release()
	if !e.current(path) || p.pendingBoard(one.Issue) {
		return boardEntry{}, nil, nil
	}
	// Do not let a slow issue read reserve the sender ahead of a landing.
	sender, err := acquireLock(ctx, path, 0)
	if errors.Is(err, errLockTimeout) {
		return boardEntry{}, nil, nil
	}
	if err != nil {
		return boardEntry{}, nil, err
	}
	if retire {
		defer sender.release()
		return boardEntry{}, nil, removeBoardRepair(path)
	}
	// A crash after charging the final attempt already spent the budget.
	if one.Tries >= BoardRepairTries {
		defer sender.release()
		return boardEntry{}, nil, one.exhaust(path)
	}
	one.Tries++
	if err := writeBoardRepair(path, one.Status, one.Tries); err != nil {
		sender.release()
		return boardEntry{}, nil, err
	}
	claim, err := openBoardRepair(path)
	if err != nil {
		sender.release()
		return boardEntry{}, nil, err
	}
	return claim, sender, nil
}

// exhaust retires the generation checked by the caller under the entry lock.
func (one *BoardRepair) exhaust(path string) error {
	if err := os.Rename(path, path+".exhausted"); err != nil {
		return err
	}
	one.State = BoardExhausted
	return syncDir(filepath.Dir(path))
}

// pendingBoard leaves the issue to recovery until its comment and reopen
// checks have settled. An unreadable receipt cannot clear that barrier.
func (p statePaths) pendingBoard(n int) bool {
	if absent(p.record) {
		return false
	}
	rec, err := readRecord(p.record)
	return err != nil || rec.Names(n)
}

func (s *Service) repairBoard(ctx context.Context, p statePaths, n int) (BoardRepair, error) {
	path := p.boardRepair(n)
	if p.pendingBoard(n) {
		return BoardRepair{}, nil
	}
	entry, err := openBoardRepair(path)
	if err != nil {
		return BoardRepair{Issue: n, State: BoardUnreadable}, nil
	}
	defer entry.file.Close()
	one := BoardRepair{Issue: n, Status: entry.status, Tries: entry.tries}
	retire := false
	if s.cfg.github() {
		b := bookkeeping{s: s}
		state := b.state(ctx, n, true)
		switch {
		case state == issueUnknown:
			one.State = BoardUnreadable
			return one, nil
		case state == issueReady || state == issueOpen && one.Status == "Done":
			retire = true
		case state == issueClosed && one.Status == "In progress":
			one.Status, one.Tries = "Done", 0
		}
	}

	claim, sender, err := entry.reserve(ctx, p, &one, retire)
	if err != nil || sender == nil {
		return one, err
	}
	defer claim.file.Close()

	moveErr := s.opt.Workspace.MoveBoard(ctx, n, one.Status)
	finish, err := boardEntryLock(context.WithoutCancel(ctx), path)
	if err != nil {
		sender.release()
		return BoardRepair{}, err
	}
	defer finish.release()
	defer sender.release()
	if !claim.current(path) {
		return BoardRepair{}, nil
	}
	switch {
	case moveErr == nil:
		one.State = BoardMoved
		return one, removeBoardRepair(path)
	case one.Tries >= BoardRepairTries:
		err := one.exhaust(path)
		return one, err
	default:
		one.State = BoardPending
		return one, nil
	}
}

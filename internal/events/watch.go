package events

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	// MaxSubscribers is how many Watch channels can be open in this process.
	MaxSubscribers = 64

	updateBuffer = 16
	pollInterval = 250 * time.Millisecond

	// Within this time of a write, a file can change again with the same size
	// and timestamp.
	settleTime = 2 * time.Second
)

// ErrTooManySubscribers reports that MaxSubscribers watches are already open.
var ErrTooManySubscribers = errors.New("events: too many subscribers")

var subscribers = make(chan struct{}, MaxSubscribers)

// Update is one step of a watched log: a row, or a reset.
type Update struct {
	// ID is the position after this update, to pass as after when watching again.
	// It is one short ASCII word, safe as an SSE event ID: the number of bytes
	// consumed and a digest of all of them. It therefore names a position in this
	// very log, and holds across restarts of the reader and copies of the file.
	ID string
	// Event is the row, nil on a reset.
	Event Event
	// Reset tells the subscriber to drop every row it holds: the log is no longer
	// the one they came from. The rows of the log as it is now follow, from the
	// first.
	Reset bool
}

// Watch delivers the rows of the log at path in file order, first those already
// there and then each one as it is written, by this process or any other.
//
// after is where to begin: "" for the first row, or the ID of the last update
// the caller handled (or the one Snapshot returned) for the row after it. What
// a subscriber holds is always what a Read of the complete lines would return.
// A Reset comes first, or in between, when that would stop being true:
//
//   - after is not a position in the log as it is now (another log, a malformed
//     or an old ID);
//   - the log was truncated or rewritten, even if it has grown past its old
//     size since;
//   - the log was rotated: another file is at path, or none. Rows written to the
//     old file up to the moment the rotation is noticed are delivered first. A
//     new file that begins with the same bytes is the same log, with no Reset.
//
// Malformed rows are skipped, as by Read. A last line with no newline is held
// back until its newline is written: half a row is never delivered, and a
// completed one is never lost. A log that does not exist yet is waited for.
//
// The channel is bounded and nothing is dropped. A subscriber that is slow only
// delays its own reading of the file, since the file is the queue. Every
// subscriber costs one goroutine and one open file, MaxSubscribers of them at
// most (ErrTooManySubscribers). They are released when ctx ends, which is how a
// caller unsubscribes: it must end ctx, also when it stops receiving.
//
// The channel closes when ctx ends, or when the log can no longer be read or
// trusted. In the second case ctx.Err() is nil, and watching again from the last
// ID returns the reason as an error.
func Watch(ctx context.Context, path string, after string) (<-chan Update, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("events: watch log: %w", err)
	}
	select {
	case subscribers <- struct{}{}:
	default:
		return nil, ErrTooManySubscribers
	}
	w := &watcher{path: path, at: newCursor(), out: make(chan Update, updateBuffer)}
	if err := w.open(); err != nil {
		<-subscribers
		return nil, fmt.Errorf("events: watch log: %w", err)
	}
	go w.run(ctx, after)
	return w.out, nil
}

// watcher is one subscription. Only its goroutine touches it after Watch.
type watcher struct {
	path string
	out  chan Update
	at   *cursor

	file *os.File // nil while there is no log
	info fs.FileInfo

	// The file as it was when its rows were last read, and whether an equal size
	// and time now prove that it has not changed since.
	size    int64
	written time.Time
	settled bool
}

func (w *watcher) run(ctx context.Context, after string) {
	defer func() {
		w.close()
		<-subscribers
		close(w.out)
	}()
	if after != "" {
		known, err := w.resume(ctx, after)
		if err != nil {
			return
		}
		if !known && w.reset(ctx) != nil {
			return
		}
	}
	tick := time.NewTicker(pollInterval)
	defer tick.Stop()
	for {
		if err := w.poll(ctx); err != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (w *watcher) send(ctx context.Context, u Update) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case w.out <- u:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// reset starts over at the first byte and tells the subscriber.
func (w *watcher) reset(ctx context.Context) error {
	w.at = newCursor()
	w.settled = false
	return w.send(ctx, Update{ID: w.at.id(), Reset: true})
}

// open opens the log when there is one.
func (w *watcher) open() error {
	f, info, err := openLog(w.path)
	if isMissing(err) {
		return nil
	}
	if err != nil {
		return err
	}
	w.file, w.info, w.settled = f, info, false
	return nil
}

func (w *watcher) close() {
	if w.file != nil {
		w.file.Close()
		w.file, w.info = nil, nil
	}
}

// resume moves to the position after names. It is false when the log does not
// hold, up to there, the bytes that the ID was made from.
func (w *watcher) resume(ctx context.Context, after string) (bool, error) {
	number, _, ok := strings.Cut(after, "-")
	offset, err := strconv.ParseInt(number, 10, 64)
	if !ok || err != nil || offset < 0 {
		return false, nil
	}
	if offset == 0 {
		return after == w.at.id(), nil
	}
	if w.file == nil {
		return false, nil
	}
	sum, last, err := digest(ctx, w.file, offset)
	if err != nil {
		return false, err
	}
	at := &cursor{offset: offset, sum: sum}
	if at.id() != after || (last != '\n' && last != '\r') {
		return false, nil
	}
	w.at = at
	return true, nil
}

// digest hashes the first n bytes of f. Fewer, when f is shorter, give another
// digest than any position at n has.
func digest(ctx context.Context, f io.ReaderAt, n int64) (hash.Hash, byte, error) {
	sum := sha256.New()
	body := io.NewSectionReader(f, 0, n)
	buf := make([]byte, readBuffer)
	last := byte(0)
	for {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		got, err := body.Read(buf)
		if got > 0 {
			sum.Write(buf[:got])
			last = buf[got-1]
		}
		if err == io.EOF {
			return sum, last, nil
		}
		if err != nil {
			return nil, 0, err
		}
	}
}

// poll brings the subscriber up to the log as it is now.
func (w *watcher) poll(ctx context.Context) error {
	named, err := os.Lstat(w.path)
	missing := isMissing(err)
	if err != nil && !missing {
		return err
	}
	if w.file != nil && (missing || !os.SameFile(named, w.info)) {
		// Rotated. The old file may hold rows written just before that.
		if err := w.advance(ctx); err != nil {
			return err
		}
		w.close()
	}
	if missing {
		if w.at.offset > 0 {
			return w.reset(ctx)
		}
		return nil
	}
	if w.file == nil {
		if err := w.open(); err != nil {
			return err
		}
		if w.file == nil {
			return nil // gone again: the next poll sees it
		}
	}
	return w.advance(ctx)
}

// advance delivers what the open file holds after the current position, having
// checked that everything before it is still what was delivered.
func (w *watcher) advance(ctx context.Context) error {
	info, err := w.file.Stat()
	if err != nil {
		return err
	}
	size, written := info.Size(), info.ModTime()
	if w.settled && size == w.size && written.Equal(w.written) {
		return nil
	}
	if w.at.offset > 0 {
		// Growth alone does not prove an append: a log that was truncated can
		// have regrown past its old end between two polls.
		same := size >= w.at.offset
		if same {
			sum, _, err := digest(ctx, w.file, w.at.offset)
			if err != nil {
				return err
			}
			same = (&cursor{offset: w.at.offset, sum: sum}).id() == w.at.id()
		}
		if !same {
			if err := w.reset(ctx); err != nil {
				return err
			}
		}
	}
	// The unterminated tail is not consumed, so the next pass reads it again.
	rows := io.NewSectionReader(w.file, w.at.offset, size-w.at.offset)
	_, _, err = scanRows(rows, w.at, func(e Event) error {
		return w.send(ctx, Update{ID: w.at.id(), Event: e})
	})
	if err != nil {
		return err
	}
	age := time.Since(written)
	w.size, w.written = size, written
	w.settled = age > settleTime || age < -settleTime
	return nil
}

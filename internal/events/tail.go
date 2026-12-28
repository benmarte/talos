package events

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
)

// ErrNoLog reports a log that does not exist, which is an empty one.
var ErrNoLog = errors.New("events: no log")

// Scan hands the rows of the last <limit> bytes of a log to <each>, oldest
// first, and keeps none of them. cut says that older rows were left out. Rows
// are read, and a log is trusted, by the rules of Read.
func Scan(path string, limit int64, each func(Event)) (cut bool, info fs.FileInfo, err error) {
	f, info, err := openLog(path)
	if isMissing(err) {
		return false, nil, ErrNoLog
	}
	if err != nil {
		return false, nil, fmt.Errorf("events: open log: %w", err)
	}
	defer f.Close()
	from := max(0, info.Size()-limit)
	// Start one byte early: only then is a row that begins there a whole one.
	start := max(0, from-1)
	rows := &rowReader{src: bufio.NewReaderSize(io.NewSectionReader(f, start, info.Size()-start), readBuffer)}
	skip := from > 0
	for {
		piece, ended, err := rows.next()
		if err != nil && err != io.EOF {
			return from > 0, info, fmt.Errorf("events: read log: %w", err)
		}
		if !skip && (ended || err == io.EOF) && !isBlank(piece) {
			if e, ok := ParseRow(piece); ok {
				each(e)
			}
		}
		if err == io.EOF {
			return from > 0, info, nil
		}
		skip = !ended
	}
}

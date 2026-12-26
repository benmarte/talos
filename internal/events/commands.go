package events

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
)

// Display prints the matching history, then optionally follows the same file
// position. A partial final line belongs to the watcher, not the snapshot.
func Display(ctx context.Context, path string, filter Filter, asJSON, follow bool, out, diag io.Writer) error {
	var rows []Event
	var skipped int
	var after string
	var err error
	if follow {
		rows, skipped, after, err = Snapshot(path)
	} else {
		rows, skipped, err = Read(path)
	}
	if err != nil {
		return err
	}
	if skipped != 0 {
		fmt.Fprintf(diag, "pipeline-events: skipped %d malformed line(s)\n", skipped)
	}
	encoder := json.NewEncoder(out)
	printRow := func(row Event) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if asJSON {
			return encoder.Encode(row)
		}
		_, err := fmt.Fprintln(out, row.Line())
		return err
	}
	for _, row := range Select(rows, filter) {
		if err := printRow(row); err != nil {
			return err
		}
	}
	if !follow {
		return nil
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	updates, err := Watch(ctx, path, after)
	if err != nil {
		return err
	}
	for update := range updates {
		if !update.Reset && filter.Match(update.Event) {
			if err := printRow(update.Event); err != nil {
				return err
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return errors.New("event log became unreadable while following")
}

// NoteBody reads no more than the hook's prefix. HandNote applies the final
// byte limit after repairing UTF-8. Only an explicit dash consumes stdin.
func NoteBody(path string, stdin io.Reader) (string, error) {
	if path == "" {
		return "", nil
	}
	if path != "-" {
		f, _, err := openLog(path)
		if err != nil {
			return "", err
		}
		defer f.Close()
		stdin = f
	}
	if stdin == nil {
		return "", os.ErrInvalid
	}
	data, err := io.ReadAll(io.LimitReader(stdin, 4096))
	return string(data), err
}

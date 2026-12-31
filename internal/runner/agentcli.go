package runner

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"
)

// ClassifyReader keeps only the same trailing window as a finished attempt,
// including when an orchestrator pipes a long transcript into --classify.
func ClassifyReader(id ID, status int, input io.Reader) (Class, error) {
	buf := make([]byte, 2*windowBytes)
	start := 0
	for {
		n, err := io.ReadFull(input, buf[start:])
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			end := start + n
			class, _ := Classify(id, status, string(buf[max(0, end-windowBytes):end]))
			return class, nil
		}
		if err != nil {
			return "", err
		}
		start = copy(buf, buf[windowBytes:])
	}
}

// DownRows is the public subset of the health file. Model holds and unknown
// keys are internal; runner-wide holds apply in both views.
func (d DownMarks) DownRows(out io.Writer, profiles bool) error {
	marks, err := d.live(time.Now())
	if err != nil {
		return err
	}
	for _, key := range slices.Sorted(maps.Keys(marks)) {
		mark := marks[key]
		if ID(key).Valid() {
			if profiles && mark.Scope == "bare" {
				continue
			}
		} else if !profiles || !strings.HasPrefix(key, "profile:") || !accountKey.MatchString(key) || !ID(key[strings.LastIndexByte(key, ':')+1:]).Valid() {
			continue
		}
		reason := strings.Map(func(r rune) rune {
			if 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' || strings.ContainsRune(":._-", r) {
				return r
			}
			return '_'
		}, mark.Reason)
		if _, err := fmt.Fprintf(out, "%s\t%s\t%.60s\n", key, mark.DownUntil, reason); err != nil {
			return err
		}
	}
	return nil
}

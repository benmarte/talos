package analytics

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

var statusFailure = regexp.MustCompile(`(?i)FAIL|CHANGES|FINDINGS|BLOCK|REJECT`)

// StatusLine folds the current branch's events, falling back to the most
// recently mentioned issue. Only a fresh dispatch can charge a transcript.
func StatusLine(rows []Event, issue int64, now time.Time, enabled func(string) bool, transcripts func(time.Time, func(Event))) string {
	if issue == 0 {
		for i := len(rows) - 1; i >= 0; i-- {
			if n, ok := positive(rows[i]["issue"]); ok {
				issue = n
				break
			}
		}
	}
	if issue == 0 {
		return ""
	}
	type finish struct {
		seq    int
		passed bool
	}
	type start struct {
		seq  int
		when time.Time
	}
	done := map[string]finish{}
	running := map[string]start{}
	var total, cache *Number
	for i, row := range rows {
		n, ok := positive(row["issue"])
		if !ok || n != issue {
			continue
		}
		kind, role := field(row, "event"), field(row, "role")
		switch {
		case kind == "merged":
			return ""
		case kind == "stage_start":
			stage, stamp := field(row, "stage"), field(row, "ts")
			t, err := time.Parse("2006-01-02T15:04:05", stamp[:min(19, len(stamp))])
			if err == nil && stage != "" && now.Sub(t) <= 6*time.Hour {
				running[stage] = start{i + 1, t}
			}
		case kind == role && role != "" && role != "orchestrator":
			done[role] = finish{i + 1, !statusFailure.MatchString(field(row, "verdict"))}
			delete(running, role)
		}
		if role != "orchestrator" {
			total = addSome(total, countOf(row["tokens"]))
			cache = addSome(cache, countOf(row["cache_read_tokens"]))
		}
	}
	groups := [][]string{{"validator"}, {"pm"}, {"developer"}, {"reviewer", "security", "adversarial"}, {"qa"}, {"merge"}}
	gates := []string{"reviewer", "security", "adversarial", "qa"}
	passed := func(role string) bool {
		last := done[role]
		if !last.passed || role == "merge" {
			return false
		}
		if slices.Contains(gates, role) {
			return last.seq > done["developer"].seq
		}
		if role == "developer" {
			for _, gate := range gates {
				if r := done[gate]; r.seq > last.seq && !r.passed {
					return false
				}
			}
		}
		return true
	}
	var label string
	var newest int
	var since time.Time
	for name, r := range running {
		if r.seq > newest {
			newest, label = r.seq, name
		}
		if since.IsZero() || r.when.Before(since) {
			since = r.when
		}
	}
	var dots strings.Builder
	touched := func(name string) bool { return done[name].seq > 0 || running[name].seq > 0 }
	for i, group := range groups {
		if i < 2 && !touched(group[0]) && slices.ContainsFunc(groups[i+1:], func(g []string) bool { return slices.ContainsFunc(g, touched) }) {
			continue
		}
		var on, active bool
		first := ""
		for _, role := range group {
			if role != "merge" && !enabled(role) {
				continue
			}
			on = true
			active = active || running[role].seq > 0
			if first == "" && !passed(role) {
				first = role
			}
		}
		switch {
		case !on:
			continue
		case active:
			dots.WriteRune('◐')
		case first == "":
			dots.WriteRune('●')
		default:
			dots.WriteRune('○')
			if label == "" {
				label = first
			}
		}
	}
	if !since.IsZero() && transcripts != nil {
		type figures struct {
			tokens Number
			cache  *Number
		}
		seen := map[string]figures{}
		record := func(f figures) { total = addSome(total, &f.tokens); cache = addSome(cache, f.cache) }
		transcripts(since, func(row Event) {
			ts := field(row, "timestamp")
			at, err := time.Parse(time.RFC3339Nano, ts)
			if err != nil || at.Before(since) {
				return
			}
			message, _ := row["message"].(map[string]any)
			usage, ok := message["usage"].(map[string]any)
			if !ok {
				return
			}
			f := figures{orZero(countOf(usage["input_tokens"])).plus(orZero(countOf(usage["output_tokens"]))).plus(orZero(countOf(usage["cache_creation_input_tokens"]))), countOf(usage["cache_read_input_tokens"])}
			if id := field(message, "id"); id != "" {
				seen[id] = f
			} else {
				record(f)
			}
		})
		for _, f := range seen {
			record(f)
		}
	}
	line := fmt.Sprintf("talos #%d stage: %s %s", issue, StatusLabel(label), dots.String())
	if total != nil && total.sign() > 0 {
		line += " " + fmtNum(*total)
	}
	if cache != nil {
		line += " · cache read " + fmtNum(*cache)
	}
	return line
}

// StatusLabel strips control sequences and punctuation from untrusted labels.
func StatusLabel(name string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsNumber(r) || r == '-' || r == '_' {
			return r
		}
		return -1
	}, name)
}

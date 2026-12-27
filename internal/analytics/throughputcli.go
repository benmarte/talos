package analytics

import (
	"errors"
	"fmt"
	"io"
	"math"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// ThroughputUsage is the usage text of talos throughput. The command layer adds
// the two record forms, which write.
const ThroughputUsage = `Usage: talos throughput report --since TS --until TS [--as-of TS] --log LOG [--log LOG2 ...]
       talos throughput compare --log PILOT --since TS --until TS [--as-of TS]
              [--baseline-log OLD ...] --baseline-since TS --baseline-until TS [--baseline-as-of TS]
              [--review REVIEWS ...]
       talos throughput record ci_timing --issue N [--pr M] --queued-at TS --started-at TS --completed-at TS
              [--at TS] [--log LOG]
       talos throughput record trial_backlog --issue N --eligible-since TS [--at TS] [--log LOG]
`

// ThroughputFiles is how the two reports reach the files their options name.
type ThroughputFiles struct {
	// Log reads an events log, given by its resolved path.
	Log func(path string) (Log, error)
	// Read loads a review file.
	Read func(path string) ([]byte, error)
	// Resolve is the absolute path with every link followed.
	Resolve func(path string) string
	// Regular says whether path is a regular file.
	Regular func(path string) bool
	// Same says whether two paths are one file.
	Same func(a, b string) bool
}

type throughputOption struct {
	name     string
	many     bool
	required bool
}

var (
	reportOptions = []throughputOption{{"--log", true, true}, {"--since", false, true}, {"--until", false, true}, {"--as-of", false, false}}
	trialOptions  = append(reportOptions[:len(reportOptions):len(reportOptions)],
		throughputOption{"--baseline-log", true, false}, throughputOption{"--baseline-since", false, true},
		throughputOption{"--baseline-until", false, true}, throughputOption{"--baseline-as-of", false, false},
		throughputOption{"--review", true, false})

	negativeNumber = regexp.MustCompile(`^-(?:[0-9]+|[0-9]*\.[0-9]+)$`)
)

// parseThroughput reads options as v0.29.0's parser does: --name VALUE or
// --name=VALUE, a name cut short while it still names one option, and the last
// of a repeated option that takes one value.
func parseThroughput(args []string, options []throughputOption) (values map[string][]string, help bool, err error) {
	values = map[string][]string{}
	var extra []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "-h" || len(arg) > 2 && strings.HasPrefix("--help", arg) {
			return nil, true, nil
		}
		name, value, inline := strings.Cut(arg, "=")
		var hits []throughputOption
		if len(name) > 2 && strings.HasPrefix(name, "--") {
			for _, o := range options {
				if o.name == name {
					hits = []throughputOption{o}
					break
				}
				if strings.HasPrefix(o.name, name) {
					hits = append(hits, o)
				}
			}
		}
		if len(hits) > 1 {
			return nil, false, fmt.Errorf("ambiguous option: %s", printable(name))
		}
		if len(hits) == 0 {
			extra = append(extra, printable(arg))
			continue
		}
		if !inline {
			i++
			if i == len(args) || len(args[i]) > 1 && args[i][0] == '-' && !negativeNumber.MatchString(args[i]) && !strings.Contains(args[i], " ") {
				return nil, false, fmt.Errorf("argument %s: expected one argument", hits[0].name)
			}
			value = args[i]
		}
		if !hits[0].many {
			values[hits[0].name] = nil
		}
		values[hits[0].name] = append(values[hits[0].name], value)
	}
	var missing []string
	for _, o := range options {
		if o.required && len(values[o.name]) == 0 {
			missing = append(missing, o.name)
		}
	}
	switch {
	case len(missing) > 0:
		return nil, false, fmt.Errorf("the following arguments are required: %s", strings.Join(missing, ", "))
	case len(extra) > 0:
		return nil, false, fmt.Errorf("unrecognized arguments: %s", strings.Join(extra, " "))
	}
	return values, false, nil
}

// Throughput runs `throughput report` or `throughput compare`: one JSON object
// on out. Nothing is written anywhere else.
func Throughput(files ThroughputFiles, args []string, out, diag io.Writer) int {
	usage := func(format string, a ...any) int {
		fmt.Fprint(diag, ThroughputUsage)
		fmt.Fprintf(diag, "talos-throughput: error: "+format+"\n", a...)
		return 2
	}
	refuse := func(format string, a ...any) int {
		fmt.Fprintf(diag, "talos-throughput: "+format+"\n", a...)
		return 1
	}
	if len(args) == 0 {
		return usage("the following arguments are required: verb")
	}
	options := reportOptions
	switch args[0] {
	case "report":
	case "compare":
		options = trialOptions
	case "-h", "--help":
		fmt.Fprint(out, ThroughputUsage)
		return 0
	default:
		return usage("invalid choice: %s (choose from report, compare, record)", reprString(args[0]))
	}
	values, help, err := parseThroughput(args[1:], options)
	if help {
		fmt.Fprint(out, ThroughputUsage)
		return 0
	}
	if err != nil {
		return usage("%v", err)
	}
	one := func(name string) string {
		if list := values[name]; len(list) > 0 {
			return list[0]
		}
		return ""
	}
	window := func(prefix string) (w throughputWindow, ok bool) {
		until := one(prefix + "until")
		asOf := one(prefix + "as-of")
		if asOf == "" {
			asOf = until
		}
		a, b, c := instantOf(one(prefix+"since")), instantOf(until), instantOf(asOf)
		if a == nil || b == nil || c == nil || *a >= *b || *b > *c {
			return w, false
		}
		return throughputWindow{*a, *b, *c}, true
	}
	const needWindow = "need --since < --until <= --as-of as ISO-8601 times"
	pilot, ok := window("--")
	if !ok {
		return usage(needWindow)
	}
	resolve := func(paths []string) []string {
		var all []string
		for _, path := range paths {
			// A log given twice (lane worktrees share one) is read once.
			if path = files.Resolve(path); !contains(all, path) {
				all = append(all, path)
			}
		}
		return all
	}
	read := func(paths []string) ([]Log, int) {
		var logs []Log
		for _, path := range paths {
			if !files.Regular(path) {
				return nil, refuse("no such log: %s", path)
			}
			log, err := files.Log(path)
			if err != nil {
				return nil, refuse("unreadable or unsafe log: %s", path)
			}
			logs = append(logs, log)
		}
		return logs, 0
	}
	own := resolve(values["--log"])
	var doc object
	if args[0] == "report" {
		logs, code := read(own)
		if code != 0 {
			return code
		}
		doc = throughputReport(logs, pilot)
	} else {
		before, ok := window("--baseline-")
		if !ok {
			return usage(needWindow)
		}
		old := own
		if len(values["--baseline-log"]) > 0 {
			old = resolve(values["--baseline-log"])
		}
		for _, path := range old {
			if contains(own, path) && before.since < pilot.until && pilot.since < before.until {
				return usage("the two windows of one log overlap")
			}
		}
		var reviews []trialReview
		for _, path := range values["--review"] {
			name := filepath.Clean(path)
			for _, log := range append(old[:len(old):len(old)], own...) {
				if files.Regular(log) && files.Same(path, log) {
					return refuse("--review needs a file apart from the events logs: %s", name)
				}
			}
			data, err := files.Read(path)
			if err != nil || !utf8.Valid(data) {
				return refuse("cannot read the review: %s", name)
			}
			more, ok := trialReviews(data)
			if !ok {
				return refuse("not an independent trial_quality review: %s", name)
			}
			reviews = append(reviews, more...)
		}
		sortReviews(reviews)
		oldLogs, code := read(old)
		if code != 0 {
			return code
		}
		logs, code := read(own)
		if code != 0 {
			return code
		}
		doc = compareTrial(newTrialSide(oldLogs, before, reviews), newTrialSide(logs, pilot, reviews))
	}
	if _, err := fmt.Fprintln(out, indentJSON(doc)); err != nil {
		return 1
	}
	return 0
}

var recordOptions = map[string][]throughputOption{
	"ci_timing": {{"--issue", false, true}, {"--queued-at", false, true}, {"--started-at", false, true}, {"--completed-at", false, true},
		{"--pr", false, false}, {"--at", false, false}, {"--log", false, false}},
	"trial_backlog": {{"--issue", false, true}, {"--eligible-since", false, true}, {"--at", false, false}, {"--log", false, false}},
}

// TrialRecord is one row for the events log that `throughput record` writes, and
// the log it names, "" for the checkout's own. The caller adds the repository.
//
// v0.29.0 reads these two events and leaves writing them to the operator, so
// there are no figures to infer here: each time is the caller's word, in order
// and not in the future. The row's own ts is when it became true, the end of CI
// or the moment the issue was eligible, so that a report over that window sees
// it without --as-of.
func TrialRecord(args []string, now time.Time) (rec Event, log string, help bool, err error) {
	if len(args) == 0 {
		return nil, "", false, errors.New("record needs ci_timing or trial_backlog")
	}
	if args[0] == "-h" || args[0] == "--help" {
		return nil, "", true, nil
	}
	options, ok := recordOptions[args[0]]
	if !ok {
		return nil, "", false, fmt.Errorf("record: no such event %s (choose from ci_timing, trial_backlog)", reprString(args[0]))
	}
	values, help, err := parseThroughput(args[1:], options)
	if help || err != nil {
		return nil, "", help, err
	}
	rec = Event{"event": args[0], "role": "orchestrator"}
	for _, name := range []string{"issue", "pr"} {
		list, given := values["--"+name]
		if !given {
			continue
		}
		n, err := strconv.ParseInt(list[0], 10, 64)
		if err != nil || n < 1 || !isDigits(list[0]) {
			return nil, "", false, fmt.Errorf("--%s must be a positive number", name)
		}
		rec[name] = n
	}
	last := ""
	for _, name := range []string{"--queued-at", "--started-at", "--completed-at", "--eligible-since", "--at"} {
		list, given := values[name]
		if !given {
			continue
		}
		at := instantOf(list[0])
		if at == nil {
			return nil, "", false, fmt.Errorf("%s must be an ISO-8601 time", name)
		}
		stamp := isoSeconds(math.Floor(*at))
		if len(stamp) != len("2006-01-02T15:04:05Z") || *at > float64(now.UnixMicro())/1e6 {
			return nil, "", false, fmt.Errorf("%s must not be in the future", name)
		}
		if name == "--at" {
			rec["ts"] = stamp
			continue
		}
		if stamp < last {
			return nil, "", false, errors.New("need --queued-at <= --started-at <= --completed-at")
		}
		last, rec["ts"] = stamp, stamp
		rec[strings.ReplaceAll(name[2:], "-", "_")] = stamp
	}
	if list, given := values["--log"]; given {
		if log = list[0]; log == "" {
			return nil, "", false, errors.New("--log needs a file")
		}
	}
	return rec, log, false, nil
}

package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/events"
	"github.com/benmarte/talos/internal/runner"
)

// oracleLaunchKeys are the launch facts that only the native driver records on
// a runner launch (events.PostStage, written from engine stageLog.attempt). The
// scripts never wrote them, so the oracle checks them here and compares the
// rest of the row as it is.
var oracleLaunchKeys = []string{"prompt_bytes", "provider", "route_source", "model_source"}

// oracleLaunchTelemetry checks the launch facts of every native stage_attempt
// and stage_complete row against what the code can write, then takes out those
// four keys, and only those, so that every other field is still compared.
func oracleLaunchTelemetry(t *testing.T, call string, got *oracleResult) {
	t.Helper()
	var out strings.Builder
	for line := range strings.Lines(got.events) {
		decoder := json.NewDecoder(strings.NewReader(line))
		decoder.UseNumber()
		var row object
		if decoder.Decode(&row) != nil || (row["event"] != "stage_attempt" && row["event"] != "stage_complete") {
			out.WriteString(line)
			continue
		}
		for _, problem := range launchTelemetryProblems(row) {
			t.Errorf("%s: native %s row %s: %s", call, row["event"], strings.TrimSpace(line), problem)
		}
		out.WriteString(withoutLaunchKeys(t, call, line, row))
	}
	got.events = out.String()
}

// withoutLaunchKeys cuts the launch keys out of the text of a row, leaving every
// other byte as oracleSide.run wrote it (it cleans paths and times after
// json.Marshal, so the row cannot be encoded again). json.Marshal sorts keys
// and escapes quotes inside strings, so `,"key":value` is found exactly once.
func withoutLaunchKeys(t *testing.T, call, line string, row object) string {
	t.Helper()
	for _, key := range oracleLaunchKeys {
		value, present := row[key]
		if !present {
			continue
		}
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("%s: %s: %v", call, key, err)
		}
		part := `,"` + key + `":` + string(data)
		if strings.Count(line, part) != 1 {
			t.Fatalf("%s: cannot find %s once in %s", call, part, strings.TrimSpace(line))
		}
		line = strings.Replace(line, part, "", 1)
	}
	return line
}

// launchTelemetryProblems says what is wrong with the launch facts of one native
// launch row, or nothing.
func launchTelemetryProblems(row object) []string {
	var problems []string
	// prompt_bytes: runner.stage.launch sets the size of the prompt once the
	// runner started, and every oracle stage is handed a prompt.
	switch n, ok := row["prompt_bytes"].(json.Number); {
	case !ok:
		problems = append(problems, fmt.Sprintf("prompt_bytes = %#v; want a positive integer", row["prompt_bytes"]))
	default:
		if v, err := n.Int64(); err != nil || v < 1 {
			problems = append(problems, fmt.Sprintf("prompt_bytes = %s; want a positive integer", n))
		}
	}
	// provider and route_source: runner.Connection.Route. Only claude, codex and
	// gemini read a route; every other runner (custom here) is unknown/default.
	provider, ok := row["provider"].(string)
	known := ok && slices.Contains(events.Providers, provider)
	if !known {
		problems = append(problems, fmt.Sprintf("provider = %#v; want one of %q", row["provider"], events.Providers))
	}
	source, ok := row["route_source"].(string)
	if !ok || !slices.Contains(events.RouteSources, source) {
		problems = append(problems, fmt.Sprintf("route_source = %#v; want one of %q", row["route_source"], events.RouteSources))
		known = false
	}
	switch id := runner.ID(fmt.Sprint(row["runner"])); id {
	case runner.Claude, runner.Codex, runner.Gemini:
	default:
		if known && (provider != runner.ProviderUnknown || source != runner.RouteDefault) {
			problems = append(problems, fmt.Sprintf("runner %s routes as %s/%s; want %s/%s",
				id, provider, source, runner.ProviderUnknown, runner.RouteDefault))
		}
	}
	// model_source: runner.stage.attempt says "configured" exactly when a valid
	// model was configured, and that model is the row's model. "reported" names a
	// model the runner's usage gave in place of a configured one; no oracle
	// stage reports one, so here it would mean a configured model was lost.
	model, configured := row["model"].(string)
	switch value, present := row["model_source"]; {
	case configured && value != "configured":
		problems = append(problems, fmt.Sprintf("model %q with model_source = %#v; want \"configured\"", model, value))
	case !configured && present:
		problems = append(problems, fmt.Sprintf("model %#v with model_source = %#v; want no model_source", row["model"], value))
	}
	return problems
}

func TestLaunchTelemetryProblems(t *testing.T) {
	row := func(extra string) object {
		decoder := json.NewDecoder(strings.NewReader(`{"event":"stage_complete","runner":"custom",` + extra + `}`))
		decoder.UseNumber()
		var r object
		if err := decoder.Decode(&r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	const facts = `"prompt_bytes":3389,"provider":"unknown","route_source":"default"`
	for _, tc := range []struct {
		name, row string
		want      string // a part of the one problem, or "" for none
	}{
		{"no model", `"model":null,` + facts, ""},
		{"configured model", `"model":"made-up-1","model_source":"configured",` + facts, ""},
		{"claude route", `"runner":"claude","model":null,"prompt_bytes":1,"provider":"bedrock","route_source":"env"`, ""},
		{"prompt_bytes missing", `"model":null,"provider":"unknown","route_source":"default"`, "prompt_bytes = <nil>"},
		{"prompt_bytes null", `"model":null,"prompt_bytes":null,"provider":"unknown","route_source":"default"`, "prompt_bytes = <nil>"},
		{"prompt_bytes zero", `"model":null,"prompt_bytes":0,"provider":"unknown","route_source":"default"`, "prompt_bytes = 0"},
		{"prompt_bytes fraction", `"model":null,"prompt_bytes":1.5,"provider":"unknown","route_source":"default"`, "prompt_bytes = 1.5"},
		{"prompt_bytes text", `"model":null,"prompt_bytes":"12","provider":"unknown","route_source":"default"`, `prompt_bytes = "12"`},
		{"provider missing", `"model":null,"prompt_bytes":1,"route_source":"default"`, "provider = <nil>"},
		{"provider empty", `"model":null,"prompt_bytes":1,"provider":"","route_source":"default"`, `provider = ""`},
		{"provider made up", `"model":null,"prompt_bytes":1,"provider":"https://gw.example","route_source":"default"`, "provider = \"https://gw.example\""},
		{"custom claims a provider", `"model":null,"prompt_bytes":1,"provider":"anthropic","route_source":"default"`, "routes as anthropic/default"},
		{"route_source missing", `"model":null,"prompt_bytes":1,"provider":"unknown"`, "route_source = <nil>"},
		{"route_source made up", `"model":null,"prompt_bytes":1,"provider":"unknown","route_source":"eu-west-1"`, `route_source = "eu-west-1"`},
		{"custom claims a route", `"model":null,"prompt_bytes":1,"provider":"unknown","route_source":"env"`, "routes as unknown/env"},
		{"model_source missing", `"model":"made-up-1",` + facts, `model_source = <nil>`},
		{"model_source reported", `"model":"made-up-1","model_source":"reported",` + facts, `model_source = "reported"`},
		{"model_source made up", `"model":"made-up-1","model_source":"guess",` + facts, `model_source = "guess"`},
		{"model_source without a model", `"model":null,"model_source":"configured",` + facts, "want no model_source"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			problems := launchTelemetryProblems(row(tc.row))
			switch {
			case tc.want == "" && len(problems) != 0:
				t.Errorf("problems %q; want none", problems)
			case tc.want != "" && (len(problems) != 1 || !strings.Contains(problems[0], tc.want)):
				t.Errorf("problems %q; want one with %q", problems, tc.want)
			}
		})
	}
}

// The facts come out of launch rows only; every other key and row stays as it
// was written. A bad fact fails through launchTelemetryProblems, tested above.
func TestOracleLaunchTelemetryKeepsTheRest(t *testing.T) {
	const legacy = `{"attempt":null,"event":"stage_complete","issue":8,"model":null,"runner":"custom","ts":"<time>","verdict":"PASS"}` + "\n"
	const native = `{"attempt":null,"event":"stage_complete","issue":8,"model":null,"prompt_bytes":3389,"provider":"unknown","route_source":"default","runner":"custom","ts":"<time>","verdict":"PASS"}` + "\n"
	const other = `{"event":"run_end","prompt_bytes":5,"provider":"unknown","summary":"\u003cx\u003e"}` + "\n"
	got := oracleResult{events: "not json\n" + native + other}
	oracleLaunchTelemetry(t, "run", &got)
	if want := "not json\n" + legacy + other; got.events != want {
		t.Errorf("events\n%s", oracleDiff(want, got.events))
	}
}

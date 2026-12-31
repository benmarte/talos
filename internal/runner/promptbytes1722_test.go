package runner

import (
	"strconv"
	"testing"
)

// #1722 AC37: each launch records only the size of the prompt it was given, at
// the launch, so prompt bytes are reported apart from measured tokens.

func TestPromptBytesAreTheSizeHandedToEachLaunch1722(t *testing.T) {
	const prompt = "Context line\nYou develop.\n---\nKeep this rule.\n\n---\n\nthe task\r\n\n"
	for _, test := range []struct {
		id      ID
		program string
		command string
	}{
		{Codex, "codex", ""},     // on stdin
		{Antigravity, "agy", ""}, // as an argument
		{Custom, "custom-agent", `custom-agent "$TALOS_ROLE"`},
	} {
		t.Run(string(test.id), func(t *testing.T) {
			h := newHarness(t)
			h.runner.Config.Agents = Agents{Runner: test.id, RunnerCmd: test.command}
			req := h.request()
			req.Task, req.Context = "the task\r\n\n", []string{"Context line\n"}
			result := h.run(req)
			equal(t, "attempts", len(result.Attempts), 1)
			equal(t, "prompt bytes", figure(result.Attempts[0].PromptBytes), strconv.Itoa(len(prompt)))
			if test.id != Antigravity {
				equal(t, "bytes the runner read", len(h.calls(test.program)[0].Prompt), len(prompt))
			}
		})
	}
}

func TestPromptBytesCountEveryRetry1722(t *testing.T) {
	h := newHarness(t)
	h.runner.Config.Agents = Agents{Runner: Claude, Model: "opus", Fallback: []string{"codex"}}
	h.fake("claude", fake{Exit: 1, Stdout: `{"type":"result","result":"API Error: 429 {}","usage":{"input_tokens":5,"output_tokens":0}}`})
	result := h.run(h.request())
	equal(t, "attempts", len(result.Attempts), 2)
	var sum int64
	for i, a := range result.Attempts {
		if a.PromptBytes == nil {
			t.Fatalf("launched attempt %d has no prompt size", i+1)
		}
		sum += *a.PromptBytes
	}
	sent := len(h.calls("claude")[0].Prompt) + len(h.calls("codex")[0].Prompt)
	equal(t, "bytes of both launches", sum, int64(sent))
	equal(t, "the failed launch counts too", figure(result.Attempts[0].PromptBytes), figure(result.Attempts[1].PromptBytes))
}

func TestPromptBytesUnknownWithoutALaunch1722(t *testing.T) {
	h := newHarness(t)
	h.runner.Config.Agents = Agents{Runner: Custom, RunnerCmd: `no-such-agent-1722 "$TALOS_ROLE"`}
	result := h.run(h.request())
	for _, a := range result.Attempts {
		if a.Launched {
			t.Fatalf("a missing program launched: %+v", a)
		}
		if a.PromptBytes != nil {
			t.Errorf("an attempt that never started records %d prompt bytes; want unknown", *a.PromptBytes)
		}
	}
}

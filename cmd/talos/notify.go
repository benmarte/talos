package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/benmarte/talos/internal/engine"
	"github.com/benmarte/talos/internal/lanes"
)

// runNotify posts one pipeline event, or previews it with --render. It exits 0
// whatever happens to the message, so a sink never stops a pipeline: only an
// unknown --render platform is an error, 2.
func runNotify(ctx context.Context, args []string, stdin *os.File, stdout, stderr io.Writer) int {
	arg := func(i int, fallback string) string {
		if i < len(args) && args[i] != "" {
			return args[i]
		}
		return fallback
	}
	event, ref, msg := arg(0, "info"), arg(1, ""), arg(2, "")
	thread, render := arg(3, ref), ""
	if event == "--render" {
		render, event, ref, msg = arg(1, "default"), arg(2, "info"), arg(3, "#0"), arg(4, "Sample message body for template preview.")
		thread = ref
	}
	if msg == "-" {
		var ok bool
		if msg, ok = noticeInput(stdin); !ok {
			fmt.Fprintln(stderr, "pipeline-notify: message '-' needs text on stdin (a heredoc), but stdin is closed or a terminal; nothing sent")
			return 0
		}
	}
	switch render {
	case "", "slack", "discord", "teams", "buzz", "default":
	default:
		fmt.Fprintf(stderr, "pipeline-notify: --render: unknown platform '%s' (slack|discord|teams|buzz|default)\n", render)
		return 2
	}
	if ctx.Err() != nil || render == "" && os.Getenv("TALOS_RESULT_READONLY") == "1" {
		return 0
	}
	env := lanes.GitEnv(os.Environ())
	cfg, code := loadConfig(ctx, env, stderr, true)
	if code != 0 {
		return 0
	}
	unsent := func(err error) int {
		fmt.Fprintf(stderr, "pipeline-notify: %v; nothing sent\n", err)
		return 0
	}
	dir, err := os.Getwd()
	if err != nil {
		return unsent(err)
	}
	warn := func(s string) { fmt.Fprintln(stderr, s) }
	e := &engine.Engine{Dir: dir, Env: env, Config: cfg, Warn: warn}
	if render == "" && os.Getenv("PIPELINE_NOTIFY_DEBUG") != "1" {
		if e, err = engine.Open(ctx, dir, env, cfg, warn); err != nil {
			return unsent(err)
		}
	}
	// Notify has written what went wrong; it is never a pipeline stop.
	_ = e.Notify(ctx, event, ref, msg, thread, render, stdout)
	return 0
}

// noticeInput reads a message as the shell does: without NUL bytes or trailing
// newlines. A terminal would wait for a person. /dev/null is a device too, but
// it answers at once, with an empty message.
func noticeInput(stdin *os.File) (string, bool) {
	info, err := stdin.Stat()
	if err != nil {
		return "", false
	}
	if info.Mode()&os.ModeCharDevice != 0 {
		if null, err := os.Stat(os.DevNull); err != nil || !os.SameFile(info, null) {
			return "", false
		}
	}
	data, err := io.ReadAll(stdin)
	if err != nil {
		return "", false
	}
	return strings.TrimRight(strings.ReplaceAll(string(data), "\x00", ""), "\n"), true
}

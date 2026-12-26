package engine

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/benmarte/talos/internal/bookkeeping"
)

func noticeDebug(out io.Writer, format string, args ...any) {
	fmt.Fprintf(out, "[pipeline-notify DEBUG] "+format+"\n", args...)
}
func noticeAnchor(id string) string { return cmp.Or(id, "(none — root post)") }

// Notify is the hand-driven entry point. A preview never dispatches a sink,
// reads thread state or records a hand-driven merge.
func (e *Engine) Notify(ctx context.Context, event, ref, message, thread, render string, out io.Writer) error {
	if out == nil {
		out = io.Discard
	}
	err := e.notify(ctx, bookkeeping.Notice{Name: event, Ref: ref, Text: message}, cmp.Or(thread, ref), render, out)
	// A sink that failed has said so already. Say here why none was tried.
	if err != nil && err != errDelivery && ctx.Err() == nil {
		decisionWarning(e.Warn, "pipeline-notify: "+err.Error()+"; nothing sent")
	}
	return err
}

func (e *Engine) notify(ctx context.Context, v bookkeeping.Notice, thread, render string, out io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !noticeEvent.MatchString(v.Name) {
		return fmt.Errorf("%w: invalid event name", errDelivery)
	}
	var n noticeData
	prepare := func(platform string) {
		if n.Event == "" {
			n = e.noticeData(ctx, v, thread, render == "" && envValue(e.Env, "PIPELINE_NOTIFY_DEBUG") != "1")
		}
		path, template := e.noticeTemplate(v.Name, platform)
		n.prepare(platform, path, template)
	}
	if render != "" {
		platform := render
		switch platform {
		case "default":
			platform = ""
		case "slack", "discord", "teams", "buzz":
		default:
			return errDelivery
		}
		v.Text, v.Body = e.noticeText(v), nil
		prepare(platform)
		rich := "no"
		if n.rich {
			rich = "yes"
		}
		fmt.Fprintf(out, "# platform: %s\n# event:    %s\n# template: %s\n# rich:     %s\n\n", render, n.Event, cmp.Or(n.path, "(none — plain-text fallback)"), rich)
		switch platform {
		case "":
			fmt.Fprintln(out, n.Message)
		case "buzz":
			fmt.Fprint(out, n.buzzText(""))
		default:
			channel, _ := e.Config.Text("notifications.slack_channel")
			fmt.Fprintf(out, "%s\n", noticeJSON(n.payload(platform, &channel), false))
		}
		return nil
	}
	if envValue(e.Env, "TALOS_RESULT_READONLY") == "1" {
		return fmt.Errorf("%w: no writes from here (a read-only stage, or not a git checkout)", errDelivery)
	}
	var debug io.Writer
	if envValue(e.Env, "PIPELINE_NOTIFY_DEBUG") == "1" {
		debug = out
		if debug == nil {
			var b strings.Builder
			debug = &b
			defer func() {
				if b.Len() != 0 {
					decisionWarning(e.Warn, strings.TrimSuffix(b.String(), "\n"))
				}
			}()
		}
	} else {
		if err := e.checkRoute(ctx); err != nil {
			return err
		}
	}
	v.Text, v.Body = e.noticeText(v), nil
	if debug == nil && out != nil && v.Name == "merged" {
		// The event log comes before the filter and needs no title.
		row := e.noticeData(ctx, v, thread, false)
		e.handMerge(ctx, &row)
	}
	filter, _ := e.Config.Text("notifications.events")
	if filter != "" && !slices.Contains(strings.Split(filter, "\n"), v.Name) {
		return nil
	}
	var failure error
	fail := func(reason string) { failure = errDelivery; decisionWarning(e.Warn, "pipeline-notify: "+reason) }
	secret := e.noticeSecrets(ctx)
	channelFor := func(platform string) string {
		name := "PIPELINE_" + strings.ToUpper(platform) + "_CHANNEL"
		if value := secret("", name); value != "" {
			return value
		}
		channel, _ := e.Config.Text("notifications." + platform + "_channel")
		return channel
	}
	for _, platform := range []string{"slack", "discord", "teams"} {
		if err := ctx.Err(); err != nil {
			return err
		}
		upper := strings.ToUpper(platform)
		if hook := secret("notifications."+platform+".webhook", upper+"_WEBHOOK_URL"); hook != "" {
			prepare(platform)
			if debug != nil {
				if platform == "teams" {
					noticeDebug(debug, "TEAMS payload=%s", noticeJSON(n.teams(), false))
				} else {
					noticeDebug(debug, "%s (webhook, no threading): %s", upper, n.Message)
				}
			} else if _, err := postNotice(ctx, hook, "", noticeJSON(n.payload(platform, nil), false)); err != nil {
				fail(platform + " webhook delivery failed")
			}
			continue
		}
		if platform == "teams" {
			continue
		}
		if channel := channelFor(platform); channel != "" {
			if token := secret("notifications."+platform+".bot_token", upper+"_BOT_TOKEN"); token != "" {
				prepare(platform)
				if err := e.sendBot(ctx, &n, platform, token, channel, debug); err != nil {
					fail(err.Error())
				}
			}
		}
	}
	if channel := channelFor("buzz"); channel != "" {
		relay := secret("", "BUZZ_RELAY_URL")
		if relay == "" {
			relay, _ = e.Config.Text("notifications.buzz_relay")
		}
		if key := secret("notifications.buzz.bot_key", "BUZZ_BOT_PRIVATE_KEY"); relay != "" && key != "" {
			prepare("buzz")
			if err := e.buzz(ctx, &n, key, relay, channel, debug); err != nil {
				fail(err.Error())
			}
		}
	}
	if cmd, _ := e.Config.Text("notifications.cmd"); cmd != "" {
		prepare("")
		body := noticeJSON(&n, true)
		timeout := e.deliveryTimeout("notifications.cmd_timeout_s", 10)
		if debug != nil {
			noticeDebug(debug, "CMD cmd=%s timeout_s=%d payload=%s", cmd, timeout/time.Second, body)
		} else if _, err := e.deliveryCommand(ctx, cmd, e.Env, timeout, body); err != nil {
			fail("notifications.cmd failed")
		}
	}
	return failure
}

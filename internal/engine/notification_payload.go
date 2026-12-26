package engine

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf16"
)

// The encoder always escapes these two; the scripts print them as they are.
var lineSeparators = regexp.MustCompile(`\\+u202[89]`)

// Match the one-line JSON used by --render, debug and command stdin. Insert
// separator spaces only outside strings; cmd and Discord thread names also
// use ASCII escapes, including surrogate pairs for supplementary characters.
func noticeJSON(payload any, ascii bool) []byte {
	var raw bytes.Buffer
	enc := json.NewEncoder(&raw)
	enc.SetEscapeHTML(false)
	if enc.Encode(payload) != nil {
		return nil
	}
	var out bytes.Buffer
	out.Grow(raw.Len())
	quoted, escape := false, false
	text := strings.TrimSuffix(raw.String(), "\n")
	if !ascii {
		text = lineSeparators.ReplaceAllStringFunc(text, func(run string) string {
			if len(run)%2 != 0 {
				return run // an escaped backslash, then plain text
			}
			sep := "\u2028"
			if strings.HasSuffix(run, "9") {
				sep = "\u2029"
			}
			return run[:len(run)-len(`\u2028`)] + sep
		})
	}
	for _, r := range text {
		if ascii && r > 126 {
			if r > 0xffff {
				a, b := utf16.EncodeRune(r)
				fmt.Fprintf(&out, `\u%04x\u%04x`, a, b)
			} else {
				fmt.Fprintf(&out, `\u%04x`, r)
			}
			continue
		}
		out.WriteRune(r)
		if escape {
			escape = false
			continue
		}
		switch r {
		case '\\':
			escape = true
		case '"':
			quoted = !quoted
		case ',', ':':
			if !quoted {
				out.WriteByte(' ')
			}
		}
	}
	return out.Bytes()
}

// JSONLine is a value as the scripts print it: one line, a space after each
// separator and only ASCII.
func JSONLine(value any) []byte { return noticeJSON(value, true) }

type slackText struct {
	Type string `json:"type"`
	Text string `json:"text"`
}
type slackBlock struct {
	Type     string      `json:"type"`
	Text     *slackText  `json:"text,omitempty"`
	Fields   []slackText `json:"fields,omitempty"`
	Elements []slackText `json:"elements,omitempty"`
}
type slackPayload struct {
	Text        string              `json:"text"`
	Blocks      []slackBlock        `json:"blocks"`
	Attachments []map[string]string `json:"attachments"`
	Channel     *string             `json:"channel,omitempty"`
	Thread      string              `json:"thread_ts,omitempty"`
}

func (n *noticeData) slack(channel *string, anchor string) slackPayload {
	plain := noticePlain(n.title, noticeSlackLink)
	full, body := n.title, n.body
	if anchor != "" {
		body = n.reply
	}
	if anchor == "" && !n.rich {
		full += "\n" + n.fencedGrid("slack")
	} else if noticeTrim(body) != "" && noticeTrim(body) != noticeTrim(n.title) {
		full += "\n\n" + body
	}
	blocks := []slackBlock{{Type: "section", Text: &slackText{"mrkdwn", noticeCut(full, 3000)}}}
	if anchor == "" && n.rich {
		fields := make([]slackText, 0, len(n.Fields))
		for _, f := range n.Fields {
			value := f["text"]
			if f["url"] != "" {
				value = "<" + f["url"] + "|" + value + ">"
			}
			fields = append(fields, slackText{"mrkdwn", "*" + f["label"] + "*\n" + value})
		}
		blocks = append(blocks, slackBlock{Type: "section", Fields: fields})
	}
	blocks = append(blocks, slackBlock{Type: "context", Elements: []slackText{{"mrkdwn", n.context}}})
	return slackPayload{plain, blocks, []map[string]string{{"color": fmt.Sprintf("#%06x", n.color), "fallback": plain}}, channel, anchor}
}

type discordField struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Inline bool   `json:"inline"`
}
type discordEmbed struct {
	Title       string            `json:"title"`
	Description string            `json:"description"`
	Color       int               `json:"color"`
	Footer      map[string]string `json:"footer"`
	Fields      []discordField    `json:"fields,omitempty"`
	URL         string            `json:"url,omitempty"`
}
type discordReference struct {
	ID   string `json:"message_id"`
	Fail bool   `json:"fail_if_not_exists"`
}
type discordPayload struct {
	Embeds    []discordEmbed    `json:"embeds"`
	Reference *discordReference `json:"message_reference,omitempty"`
}

func (n *noticeData) discord(thread, anchor string) discordPayload {
	emb := discordEmbed{Title: noticeCut(noticePlain(n.title, noticeMarkdown), 256), Color: n.color, Footer: map[string]string{"text": noticeCut(n.context, 2048)}, URL: n.primary}
	var ref *discordReference
	switch {
	case anchor != "":
		emb.Description = noticeCut(n.reply, 3900)
		if thread == "" {
			ref = &discordReference{ID: anchor}
		}
	case n.rich:
		emb.Description = noticeCut(n.body, 3900)
		for _, f := range n.Fields {
			emb.Fields = append(emb.Fields, discordField{f["label"], noticeLink(f["text"], f["url"]), true})
		}
	default:
		emb.Description = noticeCut(n.fencedGrid("discord"), 3900)
	}
	return discordPayload{[]discordEmbed{emb}, ref}
}

type discordThreadPayload struct {
	Name    string `json:"name"`
	Archive int    `json:"auto_archive_duration"`
}

func (n *noticeData) discordThread() discordThreadPayload {
	name := cmp.Or(n.Ref, n.Event)
	if t := noticeMarkdown.ReplaceAllString(n.title, "$1"); t != "" {
		name += " — " + t
	}
	return discordThreadPayload{noticeCut(strings.ReplaceAll(name, "\n", " "), 95), 1440}
}

type teamsBlock struct {
	Type    string              `json:"type"`
	Wrap    bool                `json:"wrap,omitempty"`
	Weight  string              `json:"weight,omitempty"`
	Size    string              `json:"size,omitempty"`
	Font    string              `json:"fontType,omitempty"`
	Subtle  bool                `json:"isSubtle,omitempty"`
	Spacing string              `json:"spacing,omitempty"`
	Text    string              `json:"text,omitempty"`
	Facts   []map[string]string `json:"facts,omitempty"`
}
type teamsCard struct {
	Type    string       `json:"type"`
	Version string       `json:"version"`
	Body    []teamsBlock `json:"body"`
}
type teamsAttachment struct {
	ContentType string    `json:"contentType"`
	Content     teamsCard `json:"content"`
}
type teamsPayload struct {
	Type        string            `json:"type"`
	Attachments []teamsAttachment `json:"attachments"`
}

func (n *noticeData) teams() teamsPayload {
	body := []teamsBlock{{Type: "TextBlock", Wrap: true, Weight: "Bolder", Size: "Medium", Text: n.title}}
	if n.rich {
		if n.body != "" && noticeTrim(n.body) != noticeTrim(n.title) {
			body = append(body, teamsBlock{Type: "TextBlock", Wrap: true, Text: n.body})
		}
		facts := make([]map[string]string, 0, len(n.Fields))
		for _, f := range n.Fields {
			facts = append(facts, map[string]string{"title": f["label"], "value": noticeLink(f["text"], f["url"])})
		}
		body = append(body, teamsBlock{Type: "FactSet", Facts: facts})
	} else {
		grid, links := n.grid("teams")
		body = append(body, teamsBlock{Type: "TextBlock", Wrap: true, Font: "Monospace", Text: grid})
		if links != "" {
			body = append(body, teamsBlock{Type: "TextBlock", Wrap: true, Text: links})
		}
	}
	body = append(body, teamsBlock{Type: "TextBlock", Wrap: true, Subtle: true, Spacing: "Small", Text: n.context})
	return teamsPayload{"message", []teamsAttachment{{"application/vnd.microsoft.card.adaptive", teamsCard{"AdaptiveCard", "1.4", body}}}}
}

var noticeMD = strings.NewReplacer(`\`, `\\`, "|", `\|`, "`", "'")

func (n *noticeData) buzzText(anchor string) string {
	if anchor != "" {
		if n.reply == n.title {
			return n.title
		}
		return n.title + "\n\n" + n.reply
	}
	if !n.rich {
		return "### " + n.title + "\n\n" + n.fencedGrid("buzz") + "\n"
	}
	footer := noticeMD.Replace(noticeTrim(noticeCellBreak.ReplaceAllString(n.values["REPO"], " ")))
	if pr := n.values["PR"]; pr != "" {
		if footer != "" {
			footer += " · "
		}
		footer += noticeLink("PR #"+pr, strings.ReplaceAll(noticeMD.Replace(n.values["PR_URL"]), " ", "%20"))
	}
	if footer != "" {
		return n.Message + "\n\n" + footer + "\n"
	}
	return n.Message + "\n"
}

func (n *noticeData) payload(platform string, channel *string) any {
	switch platform {
	case "slack":
		return n.slack(channel, "")
	case "discord":
		return n.discord("", "")
	case "teams":
		return n.teams()
	}
	return nil
}

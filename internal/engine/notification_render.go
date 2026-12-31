package engine

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

var noticeCleanup = []struct {
	pattern     *regexp.Regexp
	replacement string
}{
	{regexp.MustCompile(`\[[ \t]+`), "["}, {regexp.MustCompile(`[ \t]+\]\(`), "]("},
	{regexp.MustCompile(`[ \t]*·[ \t]*\[[^\]\n]*\]\([ \t]*\)`), ""},
	{regexp.MustCompile(`\[[^\]\n]*\]\([ \t]*\)[ \t]*·[ \t]*`), ""},
	{regexp.MustCompile(`\[[ \t]*\]\([^)\n]*\)`), ""},
	{regexp.MustCompile(`\[([^\]\n]*)\]\([ \t]*\)`), "$1"},
	{regexp.MustCompile(`\*\*[ \t]*\*\*`), ""},
}
var noticeDots = regexp.MustCompile(`(?:[ \t]*·)+[ \t]*$`)
var noticeLeadingDots = regexp.MustCompile(`^[ \t]*(?:·[ \t]*)+`)
var noticeBlankLines = regexp.MustCompile(`\n{3,}`)
var noticeHeading = regexp.MustCompile(`(?m)^[ \t]*#{1,6}[ \t]+(.*)$`)
var noticeBold = regexp.MustCompile(`\*\*([^*\n]+)\*\*`)
var noticeMarkdown = regexp.MustCompile(`\[([^\]\n]*)\]\([^)\n]*\)`)
var noticeLinkParts = regexp.MustCompile(`\[([^\]\n]+)\]\(([^)\n]+)\)`)
var noticeBullet = regexp.MustCompile(`(?m)^([ \t]*)[-*][ \t]+`)
var noticeSlackLink = regexp.MustCompile(`<[^|>` + noticeSpaces + `]+\|([^>]*)>`)
var noticeCellBreak = regexp.MustCompile(`[` + noticeSpaces + `]*[\r\n]+[` + noticeSpaces + `]*`)

// Whitespace here is what the pipeline's messages have always been trimmed by:
// the Unicode spaces and the four ASCII separators.
const noticeSpaces = `\s\v\x{1c}-\x{1f}\x{85}\p{Z}`

func noticeSpace(r rune) bool { return unicode.IsSpace(r) || r >= 0x1c && r <= 0x1f }

func noticeTrim(text string) string { return strings.TrimFunc(text, noticeSpace) }

func noticeDialect(platform, text string) string {
	for _, rule := range noticeCleanup {
		text = rule.pattern.ReplaceAllString(text, rule.replacement)
	}
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		line = noticeDots.ReplaceAllString(strings.TrimRightFunc(line, noticeSpace), "")
		lines[i] = noticeLeadingDots.ReplaceAllString(line, "")
	}
	text = noticeTrim(noticeBlankLines.ReplaceAllString(strings.Join(lines, "\n"), "\n\n"))
	switch platform {
	case "slack":
		text = noticeHeading.ReplaceAllString(text, "*$1*")
		text = noticeBold.ReplaceAllString(text, "*$1*")
		text = noticeLinkParts.ReplaceAllString(text, "<$2|$1>")
		text = noticeBullet.ReplaceAllString(text, "$1• ")
	case "discord", "teams":
		text = noticeHeading.ReplaceAllString(text, "**$1**")
	}
	return text
}

func (n *noticeData) prepare(platform, path, template string) {
	n.path = path
	text := noticeTrim(noticeVariable.ReplaceAllStringFunc(template, func(token string) string {
		if token == "$$" {
			return "$"
		}
		if value, ok := n.values[strings.Trim(token, "${}")]; ok {
			return defuseNotice(value)
		}
		return token
	}))
	n.rich = text != ""
	if !n.rich {
		if n.fallback == "" {
			n.fallback = n.values["ICON"] + " [talos] " + n.Event + " " + n.Ref + " — " + n.values["MSG"]
			if n.primary != "" {
				n.fallback += " (" + n.primary + ")"
			}
			n.fallback = defuseNotice(n.fallback)
		}
		text = n.fallback
	}
	n.Message = noticeDialect(platform, text)
	n.title, n.body, _ = strings.Cut(n.Message, "\n")
	n.body = cmp.Or(strings.TrimLeft(n.body, "\n"), n.title)
	n.reply = ""
	if platform == "" {
		return // notifications.cmd gets the whole message and no grid
	}
	// Drop only whole title lines. A link in the middle of the agent's
	// explanation is content, not repeated metadata.
	drop := map[string]bool{}
	for _, key := range []string{"REF_LINK", "PR_LINK"} {
		// Not defused: a title that holds a fence keeps its line in a reply.
		if link := noticeDialect(platform, n.values[key]); link != "" {
			for _, line := range strings.Split(link, "\n") {
				drop[line] = true
			}
		}
	}
	lines := strings.Split(n.body, "\n")
	kept := lines[:0]
	for _, line := range lines {
		if !drop[line] {
			kept = append(kept, line)
		}
	}
	n.reply = cmp.Or(strings.Trim(strings.Join(kept, "\n"), "\n"), n.title)
}

func noticeCut(text string, limit int) string {
	for i := range text {
		if limit == 0 {
			return text[:i]
		}
		limit--
	}
	return text
}

func noticePlain(text string, links *regexp.Regexp) string {
	text = links.ReplaceAllString(text, "$1")
	return noticeTrim(strings.Map(func(r rune) rune {
		if r == '*' || r == '_' || r == '`' {
			return -1
		}
		return r
	}, text))
}

func noticeCell(text string) string {
	return defuseNotice(noticeTrim(noticeCellBreak.ReplaceAllString(text, " ")))
}

func noticeWord(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r) }

func noticeLetter(r rune) bool { return noticeWord(r) && !unicode.IsDigit(r) }

// noticeChunks cuts a grid value where a line may break: around spaces, after
// the hyphen of a hyphenated word, and around a dash between two words.
func noticeChunks(text []rune) [][]rune {
	at := func(i int) rune {
		if i < 0 || i >= len(text) {
			return 0
		}
		return text[i]
	}
	// dash gives the end of a run of two or more hyphens between words.
	dash := func(i int) int {
		if !noticeWord(at(i-1)) && !strings.ContainsRune(`!"'&.,?`, at(i-1)) {
			return 0
		}
		end := i
		for at(end) == '-' {
			end++
		}
		if end-i < 2 || !noticeWord(at(end)) {
			return 0
		}
		return end
	}
	hyphenated := func(i int) bool {
		if at(i) != '-' || !noticeLetter(at(i-1)) || !noticeLetter(at(i+1)) {
			return false
		}
		before := noticeLetter(at(i-2)) || at(i-2) == '-' && noticeLetter(at(i-3))
		return before && (noticeLetter(at(i+2)) || at(i+2) == '-' && noticeLetter(at(i+3)))
	}
	var chunks [][]rune
	for i := 0; i < len(text); {
		end := i + 1
		if text[i] == ' ' {
			for at(end) == ' ' {
				end++
			}
		} else if run := dash(i); run > 0 {
			end = run
		} else {
			for ; end < len(text) && text[end] != ' ' && dash(end) == 0; end++ {
				if hyphenated(end) {
					end++
					break
				}
			}
		}
		chunks = append(chunks, text[i:end])
		i = end
	}
	return chunks
}

// Wrap grid values by Unicode code point, retaining interior whitespace and
// splitting long tokens rather than letting them push the next cell over.
func noticeWrap(value string) []string {
	const width = 58
	var text []rune
	for _, r := range value {
		switch r {
		case '\t':
			for text = append(text, ' '); len(text)%8 != 0; {
				text = append(text, ' ')
			}
		case '\n', '\v', '\f', '\r':
			text = append(text, ' ')
		default:
			text = append(text, r)
		}
	}
	blank := func(chunk []rune) bool { return noticeTrim(string(chunk)) == "" }
	var lines []string
	for chunks := noticeChunks(text); len(chunks) > 0; {
		if len(lines) > 0 && blank(chunks[0]) {
			chunks = chunks[1:]
		}
		size, count := 0, 0
		for count < len(chunks) && size+len(chunks[count]) <= width {
			size += len(chunks[count])
			count++
		}
		line := slices.Clone(chunks[:count])
		chunks = chunks[count:]
		if len(chunks) > 0 && len(chunks[0]) > width && size < width {
			long, end := chunks[0], width-size
			if at := strings.LastIndexByte(string(long[:end]), '-'); at > 0 && strings.Trim(string(long[:end])[:at], "-") != "" {
				end = utf8.RuneCountInString(string(long[:end])[:at]) + 1
			}
			line = append(line, long[:end])
			chunks[0] = long[end:]
		}
		if len(line) > 0 && blank(line[len(line)-1]) {
			line = line[:len(line)-1]
		}
		if len(line) > 0 {
			lines = append(lines, string(slices.Concat(line...)))
		}
	}
	if len(lines) == 0 {
		return []string{""}
	}
	return lines
}

func (n *noticeData) grid(platform string) (string, string) {
	comment := n.reply
	if n.primary != "" {
		comment = strings.TrimSuffix(strings.TrimRightFunc(comment, noticeSpace), "("+n.primary+")")
	}
	comment = noticeCell(comment)
	width := 0
	if comment != "" {
		width = len("Comment")
	}
	for _, f := range n.Fields {
		width = max(width, len(f["label"]))
	}
	var rows, links []string
	row := func(label, value string) {
		for i, chunk := range noticeWrap(value) {
			if i > 0 {
				label = ""
			}
			rows = append(rows, label+strings.Repeat(" ", width+2-len(label))+chunk)
		}
	}
	if comment != "" {
		row("Comment", comment)
	}
	for _, f := range n.Fields {
		row(f["label"], noticeCell(f["text"]))
		if url := f["url"]; url != "" {
			label := f["label"] + " " + f["text"]
			if platform == "slack" {
				links = append(links, "<"+url+"|"+label+">")
			} else {
				links = append(links, noticeLink(label, url))
			}
		}
	}
	return strings.Join(rows, "\n"), strings.Join(links, " · ")
}

func (n *noticeData) fencedGrid(platform string) string {
	grid, links := n.grid(platform)
	text := "```\n" + grid + "\n```"
	if links != "" {
		if platform == "buzz" {
			text += "\n"
		}
		text += "\n" + links
	}
	return text
}

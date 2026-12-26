package main

import (
	"bytes"
	"encoding/json"
	"html"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

func buzzURL(target string) bool {
	if (!strings.HasPrefix(target, "https://") && !strings.HasPrefix(target, "http://")) || !utf8.ValidString(target) || utf8.RuneCountInString(target) > 2048 || strings.ContainsAny(target, "\\<>\"") || strings.ContainsFunc(target, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsPrint(r) }) {
		return false
	}
	u, err := url.Parse(target)
	if err != nil || u.Hostname() == "" || u.User != nil || strings.HasSuffix(u.Host, ":") {
		return false
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return false
		}
	}
	return true
}

// Use exact JSON keys, not encoding/json's case-insensitive struct matching.
func buzzNeed(raw json.RawMessage, target string) bool {
	var fields map[string]json.RawMessage
	var needs []json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || json.Unmarshal(fields["needs"], &needs) != nil {
		return false
	}
	for _, item := range needs {
		var need map[string]json.RawMessage
		var link string
		if json.Unmarshal(item, &need) == nil && json.Unmarshal(need["url"], &link) == nil && link == target {
			return true
		}
	}
	return false
}

var (
	buzzTag       = regexp.MustCompile(`^<(/?)([A-Za-z][A-Za-z0-9:._-]*)`)
	buzzAttribute = regexp.MustCompile(`^([^\s\x0c"'<>/=]+)(?:[\s\x0c]*=[\s\x0c]*(?:"([^"]*)"|'([^']*)'|([^\s\x0c"'<>` + "`" + `=]+)))?`)
)

// Parse the start tags of Talos's static HTML, not arbitrary occurrences of
// href= in comments, text, quoted attributes or raw-text elements. A malformed
// or ambiguous tag cannot authorize an opener. Consume each attribute once.
func buzzHref(page []byte, target string) bool {
	for {
		i := bytes.IndexByte(page, '<')
		if i < 0 {
			return false
		}
		page = page[i:]
		if bytes.HasPrefix(page, []byte("<!--")) {
			_, rest, found := bytes.Cut(page[4:], []byte("-->"))
			if !found {
				return false
			}
			page = rest
			continue
		}
		if len(page) >= 10 && bytes.EqualFold(page[:10], []byte("<!doctype ")) {
			_, rest, found := bytes.Cut(page, []byte(">"))
			if !found {
				return false
			}
			page = rest
			continue
		}
		m := buzzTag.FindSubmatch(page)
		if m == nil {
			return false
		}
		closing, name := len(m[1]) != 0, strings.ToLower(string(m[2]))
		page = page[len(m[0]):]
		var href []byte
		seen := false
		for {
			rest := bytes.TrimLeft(page, " \t\n\r\f")
			if len(rest) > 0 && rest[0] == '>' {
				page = rest[1:]
				break
			}
			if bytes.HasPrefix(rest, []byte("/>")) {
				page = rest[2:]
				break
			}
			if closing || len(rest) == len(page) {
				return false
			}
			attr := buzzAttribute.FindSubmatch(rest)
			if attr == nil {
				return false
			}
			page = rest[len(attr[0]):]
			if bytes.EqualFold(attr[1], []byte("href")) {
				if seen {
					return false
				}
				seen = true
				for _, v := range attr[2:] {
					if v != nil {
						href = v
						break
					}
				}
			}
		}
		if closing {
			continue
		}
		if href != nil && html.UnescapeString(string(href)) == target {
			return true
		}
		switch name {
		case "plaintext":
			return false
		case "style", "script", "title", "textarea", "iframe", "xmp", "noembed", "noframes", "noscript":
			end := []byte("</" + name + ">")
			for {
				i := bytes.IndexByte(page, '<')
				if i < 0 || len(page)-i < len(end) {
					return false
				}
				if bytes.EqualFold(page[i:i+len(end)], end) {
					page = page[i+len(end):]
					break
				}
				page = page[i+1:]
			}
		}
	}
}

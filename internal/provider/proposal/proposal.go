// Package proposal constructs a numbered PM spec from trusted issue history.
package proposal

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

var (
	headingTag   = regexp.MustCompile(`(?i)<h[1-6]\b`)
	headingNoise = regexp.MustCompile("<[^<>]*>|[#*_`]")
	sectionHead  = regexp.MustCompile(`^ {0,3}##[ \t]+(.+?)\s*$`)
	sectionFence = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})")
	versionLine  = regexp.MustCompile(`(?m)^Design v([1-9][0-9]{0,8})$`)
	componentRef = regexp.MustCompile("(?m)^Components: `([^`\\r\\n]+)`[ \\t]+(\\S[^\\r\\n]*)$")
	stateLine    = regexp.MustCompile(`(?m)^<!-- talos:design-state ([A-Za-z0-9+/=]+) -->$`)
	hashedUpload = regexp.MustCompile(`^[a-f0-9]{64}-[A-Za-z0-9_.-]+$`)
	uploadURL    = regexp.MustCompile(`^https?://[^\s\p{Z}\x{85}<>()]+$`)
)

// ReviewMode fetches version history without the owner's label timeline.
// When approval is enabled the provider must enforce author verification.
func ReviewMode(approval string) string {
	if approval == "pm" || approval == "owner" {
		return "1"
	}
	return "history"
}

// HoldsThreat also catches HTML headings that a work item would render as a heading.
func HoldsThreat(section string) bool {
	for line := range strings.SplitSeq(section, "\n") {
		words := strings.Fields(html.UnescapeString(headingNoise.ReplaceAllString(line, " ")))
		if headingTag.MatchString(line) || strings.EqualFold(strings.Join(words, " "), "threat model") {
			return true
		}
	}
	return false
}

// sections finds level-two boundaries outside fenced examples. Ambiguous edits
// must not change either the design or the threat model.
func sections(text string) (map[string][2]int, error) {
	spans := map[string][2]int{}
	fence, active, pos := "", "", 0
	for line := range strings.SplitAfterSeq(text, "\n") {
		mark := sectionFence.FindStringSubmatch(line)
		switch {
		case fence != "":
			if mark != nil && strings.HasPrefix(mark[1], fence) && strings.TrimSpace(line[len(mark[0]):]) == "" {
				fence = ""
			}
		case mark != nil:
			fence = mark[1]
		default:
			if m := sectionHead.FindStringSubmatch(strings.TrimRightFunc(line, unicode.IsSpace)); m != nil {
				if active != "" {
					spans[active] = [2]int{spans[active][0], pos}
					active = ""
				}
				if m[1] == "Design" || m[1] == "Threat model" {
					active = m[1]
					if _, ok := spans[active]; ok {
						return nil, errors.New("duplicate " + active)
					}
					spans[active] = [2]int{pos, len(text)}
				}
			}
		}
		pos += len(line)
	}
	if fence != "" {
		return nil, errors.New("unclosed code fence")
	}
	return spans, nil
}

func replace(spec, name, section string) (string, error) {
	spans, err := sections(spec)
	if err != nil {
		return "", err
	}
	at, ok := spans[name]
	if !ok {
		at = [2]int{len(spec), len(spec)}
	}
	parts := []string{strings.TrimRightFunc(spec[:at[0]], unicode.IsSpace), section, strings.TrimLeftFunc(spec[at[1]:], unicode.IsSpace)}
	return strings.Join(slices.DeleteFunc(parts, func(s string) bool { return s == "" }), "\n\n"), nil
}

// History holds only the provider-filtered design comments. Azure work items
// discard blank lines, unlike markdown-native issue trackers.
type History struct {
	Version      int
	Owner, Azure bool
	Base         string
	Git          func(...string) string
	picture      string
}

// Note collects comments in creation order. A PM decision is not an upload.
func (h *History) Note(body string) {
	if strings.HasSuffix(strings.TrimSpace(body), "<!-- talos:design -->") {
		h.picture = strings.ReplaceAll(body, "\r\n", "\n")
	}
}

// Publish returns the updated spec, or an empty string for an unchanged proposal.
func (h History) Publish(spec, section string) (string, error) {
	lines := strings.SplitN(strings.TrimSpace(section), "\n", 3)
	if len(lines) < 2 || lines[0] != "## Design" || lines[1] != "kind: ui" && lines[1] != "kind: flow" {
		return "", errors.New("expected ## Design followed by kind: ui or kind: flow")
	}
	if versionLine.MatchString(section) {
		return "", errors.New("Talos assigns the version")
	}
	content := ""
	if len(lines) > 2 {
		content = strings.TrimSpace(lines[2])
	}
	if lines[1] == "kind: ui" && !h.Owner {
		if err := h.requireReference(content); err != nil {
			return "", err
		}
	}
	if h.picture != "" && (lines[1] == "kind: ui" || strings.Contains(content, "https://")) {
		files, err := proposedFiles(h.picture)
		if err != nil {
			return "", err
		}
		var links strings.Builder
		for _, file := range files {
			_, label, _ := strings.Cut(file.Name, "-")
			links.WriteString("\n\n")
			if *file.Image {
				links.WriteByte('!')
			}
			fmt.Fprintf(&links, "[%s](%s)", label, file.URL)
		}
		content += links.String()
	}
	numbered := func(version int) (string, error) {
		text := strings.TrimSpace(fmt.Sprintf("## Design\n%s\n\nDesign v%d\n\n%s", lines[1], version, content))
		spans, err := sections(text)
		if err != nil {
			return "", err
		}
		if spans["Design"] != [2]int{0, len(text)} {
			return "", errors.New("expected one Design section")
		}
		return replace(spec, "Design", text)
	}
	if h.Version > 0 {
		current, err := numbered(h.Version)
		if err != nil {
			return "", err
		}
		if !h.Azure && current == strings.TrimSpace(spec) || h.Azure && slices.Equal(visible(current), visible(spec)) {
			return "", nil
		}
	}
	if h.Owner {
		var err error
		spec, err = replace(spec, "Threat model", "")
		if err != nil {
			return "", err
		}
		spec = strings.TrimSpace(spec)
	}
	return numbered(h.Version + 1)
}

func visible(text string) []string {
	return slices.DeleteFunc(strings.Split(text, "\n"), func(line string) bool { return strings.TrimSpace(line) == "" })
}

type attachment struct {
	Name    string  `json:"n"`
	URL     string  `json:"u"`
	Image   *bool   `json:"i"`
	Missing *string `json:"x"`
}

func proposedFiles(picture string) ([]attachment, error) {
	packed := stateLine.FindAllStringSubmatch(picture, 2)
	if len(packed) != 1 {
		return nil, errors.New("missing attachment manifest")
	}
	invalid := errors.New("invalid attachment manifest")
	raw, err := base64.StdEncoding.DecodeString(packed[0][1])
	if err != nil {
		return nil, invalid
	}
	stream := bytes.NewReader(raw)
	z, err := zlib.NewReader(stream)
	if err != nil {
		return nil, invalid
	}
	defer z.Close()
	const limit = 512 * 1024
	plain, err := io.ReadAll(io.LimitReader(z, limit+1))
	var state struct {
		Proposed []attachment `json:"p"`
	}
	if err != nil || len(plain) > limit || stream.Len() != 0 || json.Unmarshal(plain, &state) != nil {
		return nil, invalid
	}
	if len(state.Proposed) == 0 {
		return nil, errors.New("empty attachment manifest")
	}
	for _, file := range state.Proposed {
		if file.Image == nil || file.Missing == nil || *file.Missing != "" || !hashedUpload.MatchString(file.Name) || !uploadURL.MatchString(file.URL) || !strings.Contains(file.URL, file.Name) {
			return nil, errors.New("unavailable or unversioned attachment")
		}
	}
	return state.Proposed, nil
}

// Inspect committed shadcn metadata, never a proposed file or checkout override.
func (h History) requireReference(design string) error {
	tree := strings.TrimSpace(h.Git("rev-parse", "--verify", "refs/remotes/origin/"+h.Base+"^{tree}"))
	if tree == "" {
		tree = "HEAD"
	}
	found := h.Git("grep", "--no-textconv", "-zlF", "ui.shadcn.com/schema.json", tree, "--", ":(glob)**/components.json")
	for entry := range strings.SplitSeq(found, "\x00") {
		_, file, ok := strings.Cut(entry, ":")
		if !ok || file == "" {
			continue
		}
		raw := h.Git("cat-file", "blob", tree+":"+file)
		var manifest struct {
			Schema string `json:"$schema"`
		}
		if json.Unmarshal([]byte(raw), &manifest) != nil || manifest.Schema != "https://ui.shadcn.com/schema.json" {
			continue
		}
		if refs := componentRef.FindAllStringSubmatch(design, 2); len(refs) == 1 {
			name, controls := refs[0][1], refs[0][2]
			parts := strings.Split(name, "/")
			source := slices.Contains([]string{".tsx", ".jsx", ".ts", ".js", ".vue", ".svelte", ".astro"}, path.Ext(name)) && !slices.Contains(parts, ".") && !slices.Contains(parts, "..") && !slices.Contains(parts, "")
			if source && strings.ContainsFunc(controls, func(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r) }) {
				item := h.Git("--literal-pathspecs", "ls-tree", "-z", tree, "--", name)
				_, pathName, _ := strings.Cut(item, "\t")
				if strings.HasPrefix(item, "100") && pathName == name+"\x00" {
					return nil
				}
			}
		}
		return errors.New("shadcn UI needs one Components: `path/to/component.tsx` — controls and variants line citing an existing base-branch source file")
	}
	return nil
}

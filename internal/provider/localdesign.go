package provider

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
)

const designDir = ".talos/design"

func (c *Client) localDesign(ctx context.Context, verb string, args []string, stdin []byte) ([]byte, error, bool) {
	switch verb {
	case "design-write", "design-copy", "design-serve", "design-kit", "draft-append":
	default:
		return nil, nil, false
	}
	dry := slices.Contains(args, "--dry-run")
	if dry || slices.Contains(args, "--allow-closed") {
		args = slices.DeleteFunc(slices.Clone(args), func(s string) bool { return s == "--dry-run" || s == "--allow-closed" })
	}
	var out []byte
	var err error
	switch verb {
	case "draft-append":
		out, err = c.draftAppend(ctx, args, stdin, dry)
	case "design-serve":
		out, err = c.designServe(ctx, args, dry)
	case "design-kit":
		out, err = c.designKit(ctx, dry)
	case "design-write", "design-copy":
		out, err = c.designAsset(verb, args, stdin, dry)
	}
	return out, err, true
}

var (
	designNumber = regexp.MustCompile(`^[0-9]+$`)
	designPath   = regexp.MustCompile(`^[A-Za-z0-9_./@+-]+$`)
)

func (c *Client) designAsset(verb string, args []string, stdin []byte, dry bool) ([]byte, error) {
	arg := "name"
	if verb == "design-copy" {
		arg = "repo path"
	}
	usage := "; Usage: " + verb + " <issue> <" + arg + ">"
	issue := ""
	if len(args) > 0 {
		issue = args[0]
	}
	if !designNumber.MatchString(issue) {
		return nil, failure{1, verb + ": <issue> must be a number (got '" + issue + "')" + usage}
	}
	if len(args) != 2 || args[1] == "" {
		return nil, failure{1, verb + ": exactly one " + arg + " is required" + usage}
	}
	root, err := os.OpenRoot(c.opts.Dir)
	if err != nil {
		return nil, failure{1, verb + ": could not open checkout"}
	}
	defer root.Close()
	if verb == "design-copy" {
		return designCopy(root, strings.TrimPrefix(args[1], "./"), dry)
	}
	return designWrite(root, args[1], stdin, dry)
}

func designWrite(root *os.Root, name string, stdin []byte, dry bool) ([]byte, error) {
	if strings.ContainsAny(name, `/\`) || strings.Contains(name, "..") {
		return nil, failure{1, "design-write: '" + name + "' is not a plain file name; nothing written"}
	}
	// Sanitize bytes, not runes, matching the C-locale filename filter.
	var clean strings.Builder
	for i := 0; i < len(name) && clean.Len() < 120; i++ {
		b := name[i]
		if !(b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || b == '.' || b == '_') {
			b = '-'
		}
		if clean.Len() > 0 || b != '-' && b != '.' {
			clean.WriteByte(b)
		}
	}
	if clean.Len() == 0 {
		return nil, failure{1, "design-write: '" + name + "' has no usable name; nothing written"}
	}
	name = clean.String()
	dest := designDir + "/" + name
	dir, err := designFolder(root, designDir, !dry)
	if err == nil {
		defer dir.Close()
		err = designPublish(dir, name, bytes.NewReader(stdin), dry)
	}
	if errors.Is(err, errDesignLink) {
		return nil, failure{1, "design-write: .talos, .talos/design or '" + name + "' is a symlink; nothing written"}
	}
	if dry && (err == nil || errors.Is(err, os.ErrNotExist)) {
		return []byte("[dry-run] write stdin to " + dest + "\n"), nil
	}
	if dir == nil {
		return nil, failure{1, "design-write: could not create " + designDir}
	}
	if err != nil {
		return nil, failure{1, "design-write: could not write " + dest}
	}
	return []byte(dest + "\n"), nil
}

func designCopy(root *os.Root, rel string, dry bool) ([]byte, error) {
	bad := func(reason string) ([]byte, error) {
		return nil, failure{1, "design-copy: '" + rel + "'" + reason + "; nothing copied"}
	}
	const invalid = " is not a plain path inside the repo (no .., .git or .talos)"
	if !fs.ValidPath(rel) || !designPath.MatchString(rel) {
		return bad(invalid)
	}
	for part := range strings.SplitSeq(rel, "/") {
		if strings.EqualFold(part, ".git") || strings.EqualFold(part, ".talos") {
			return bad(invalid)
		}
	}
	switch strings.ToLower(path.Ext(rel)) {
	case ".css", ".woff", ".woff2", ".ttf", ".otf", ".png", ".jpg", ".jpeg", ".gif", ".svg", ".webp":
	default:
		return bad(" is not a stylesheet, font or image (.css .woff .woff2 .ttf .otf .png .jpg .jpeg .gif .svg .webp)")
	}
	const missing = ": the source is missing, is not a regular file or is a symlink"
	folder, name := path.Dir(rel), path.Base(rel)
	source, err := designFolder(root, folder, false)
	if errors.Is(err, errDesignLink) {
		return bad(": a folder above the source is a symlink")
	}
	if err != nil {
		return bad(missing)
	}
	defer source.Close()
	file, err := designFile(source, name, os.O_RDONLY)
	if err != nil {
		return bad(missing)
	}
	defer file.Close()
	dest := designDir + "/" + rel
	dir, err := designFolder(root, path.Dir(dest), !dry)
	if err == nil {
		defer dir.Close()
		err = designPublish(dir, name, file, dry)
	}
	if errors.Is(err, errDesignLink) {
		return bad(": the design folder, or a folder in it, is a symlink")
	}
	if dry && (err == nil || errors.Is(err, os.ErrNotExist)) {
		return fmt.Appendf(nil, "[dry-run] copy %s to %s\n", rel, dest), nil
	}
	if err != nil {
		return nil, failure{1, "design-copy: could not copy " + rel + " to " + dest}
	}
	return []byte(dest + "\n"), nil
}

package provider

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
)

var draftName = regexp.MustCompile(`^[a-z0-9-]+$`)

func (c *Client) draftAppend(ctx context.Context, args []string, stdin []byte, dry bool) ([]byte, error) {
	if len(args) != 3 || args[1] != "--body-file" || args[2] != "-" {
		return nil, failure{2, "draft-append: Usage: draft-append <name> --body-file - (the text comes only from stdin)"}
	}
	if !draftName.MatchString(args[0]) {
		return nil, failure{1, "draft-append: <name> must be [a-z0-9-]+; nothing written"}
	}
	if stdin == nil {
		return nil, failure{1, "draft-append --body-file -: stdin is closed or a terminal; pipe the text in (heredoc)"}
	}
	cwd, err := filepath.EvalSymlinks(c.opts.Dir)
	if err != nil {
		return nil, failure{1, "draft-append: could not resolve checkout"}
	}
	top := c.git(ctx, "rev-parse", "--show-toplevel")
	if top == "" {
		top = cwd
	}
	rel, err := filepath.Rel(top, cwd)
	if err != nil || !filepath.IsLocal(rel) {
		return nil, failure{1, "draft-append: could not resolve checkout"}
	}
	name := args[0] + ".md"
	const folder = ".talos/drafts"
	full := filepath.Join(top, folder, name)
	shown := full
	if rel == "." {
		shown = folder + "/" + name
	}
	unwritable := failure{1, "draft-append: could not write '" + full + "'"}
	root, err := os.OpenRoot(top)
	if err != nil {
		return nil, unwritable
	}
	defer root.Close()
	dir, err := designFolder(root, folder, !dry)
	if err == nil {
		defer dir.Close()
		_, err = designStat(dir, name)
	}
	if errors.Is(err, errDesignLink) {
		linked := full
		var pathErr *os.PathError
		if errors.As(err, &pathErr) {
			linked = filepath.Join(top, folder)
			if pathErr.Path == ".talos" {
				linked = filepath.Join(top, ".talos")
			}
		}
		return nil, failure{1, "draft-append: '" + linked + "' is a symlink; nothing written"}
	}
	if dir != nil && errors.Is(err, os.ErrInvalid) {
		return nil, failure{1, "draft-append: '" + full + "' is not a regular file; nothing written"}
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, unwritable
	}
	if dry {
		return []byte("[dry-run] append stdin to " + shown + "\n"), nil
	}
	if dir == nil {
		return nil, unwritable
	}
	c.ignoreDrafts(ctx, top)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	file, err := designFile(dir, name, os.O_WRONLY|os.O_CREATE|os.O_APPEND)
	if err != nil {
		return nil, unwritable
	}
	_, writeErr := file.Write(stdin)
	info, statErr := file.Stat()
	if file.Close() != nil || writeErr != nil || statErr != nil {
		return nil, unwritable
	}
	return fmt.Appendf(nil, "path=%s bytes=%d\n", shown, info.Size()), nil
}

// Exclusions are best effort, including for an unversioned checkout. Never
// edit a tracked .gitignore or unstage existing content.
func (c *Client) ignoreDrafts(ctx context.Context, top string) {
	common := c.git(ctx, "-C", top, "rev-parse", "--git-common-dir")
	if common == "" {
		return
	}
	if !filepath.IsAbs(common) {
		common = filepath.Join(top, common)
	}
	if notify, _ := ctx.Value(noticesKey{}).(func(string)); notify != nil && c.git(ctx, "-C", top, "ls-files", "--", ".talos") != "" {
		notify("talos: .talos/ has tracked content in this repository; Talos keeps run state under the git common dir, never writes the tracked .talos/, and leaves it alone")
	}
	info, err := os.Lstat(common)
	if err != nil || !info.IsDir() {
		return
	}
	root, err := os.OpenRoot(common)
	if err != nil {
		return
	}
	defer root.Close()
	dir, err := designFolder(root, "info", true)
	if err != nil {
		return
	}
	defer dir.Close()
	file, err := designFile(dir, "exclude", os.O_RDWR|os.O_CREATE|os.O_APPEND)
	if err != nil {
		return
	}
	defer file.Close()
	data, err := io.ReadAll(file)
	if err != nil {
		return
	}
	var add string
	for _, pattern := range []string{".talos/", ".talos-lane-home", ".talos-lane-auto"} {
		found := false
		for line := range bytes.SplitSeq(data, []byte{'\n'}) {
			if string(line) == pattern {
				found = true
				break
			}
		}
		if !found {
			add += pattern + "\n"
		}
	}
	if add != "" {
		if len(data) > 0 && data[len(data)-1] != '\n' {
			add = "\n" + add
		}
		_, _ = file.WriteString(add)
	}
}

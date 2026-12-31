package provider

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/benmarte/talos"
)

const (
	mermaidPackage = "mermaid@11.4.1"
	mermaidFile    = "mermaid.min.js"
)

func (c *Client) designKit(ctx context.Context, dry bool) ([]byte, error) {
	page, err := fs.ReadFile(talos.Distribution(), "templates/mermaid/render.html")
	if err != nil {
		return nil, failure{1, "design-kit: this install has no templates/mermaid/render.html; reinstall Talos"}
	}
	if dry {
		return []byte("[dry-run] fill .talos/design with render.html and mermaid.min.js (npm install --ignore-scripts " + mermaidPackage + ")\n"), nil
	}
	unwritable := failure{1, "design-kit: could not write " + designDir}
	root, err := os.OpenRoot(c.opts.Dir)
	if err != nil {
		return nil, unwritable
	}
	defer root.Close()
	dir, err := designFolder(root, designDir, true)
	if err != nil {
		return nil, unwritable
	}
	defer dir.Close()
	_, err = designStat(dir, mermaidFile)
	install := errors.Is(err, os.ErrNotExist)
	if err != nil && !install {
		return nil, unwritable
	}
	if err := designPublish(dir, "render.html", bytes.NewReader(page), false); err != nil {
		return nil, unwritable
	}
	if install {
		if err := c.installMermaid(ctx, dir); err != nil {
			return nil, err
		}
	}
	return []byte(designDir + "\n"), nil
}

func (c *Client) installMermaid(ctx context.Context, dir *os.Root) error {
	failed := failure{1, "design-kit: npm could not install " + mermaidPackage + " (see .talos/design/npm.log)"}
	missing := failure{1, "design-kit: " + mermaidPackage + " has no dist/mermaid.min.js"}
	// npm must not see a checkout's .npmrc, package.json, or a planted
	// node_modules symlink. Publish only the browser bundle, not the tree.
	prefix, err := os.MkdirTemp("", "talos-mermaid-")
	if err != nil {
		return failed
	}
	defer os.RemoveAll(prefix)
	log, err := designOutput(dir, "npm.log")
	if err != nil {
		return failure{1, "design-kit: could not write .talos/design/npm.log"}
	}
	err = c.runDesignNPM(ctx, prefix, log)
	if log.Close() != nil || err != nil {
		return failed
	}
	root, err := os.OpenRoot(prefix)
	if err != nil {
		return missing
	}
	defer root.Close()
	dist, err := designFolder(root, "node_modules/mermaid/dist", false)
	if err != nil {
		return missing
	}
	defer dist.Close()
	file, err := designFile(dist, mermaidFile, os.O_RDONLY)
	if err != nil {
		return missing
	}
	defer file.Close()
	// A failed copy must not become the next invocation's cached script.
	unwritable := failure{1, "design-kit: could not write .talos/design/mermaid.min.js"}
	js, err := designFile(dir, mermaidFile, os.O_CREATE|os.O_EXCL|os.O_WRONLY)
	if err != nil {
		return unwritable
	}
	n, err := io.Copy(js, file)
	if js.Close() != nil || err != nil || n == 0 {
		dir.Remove(mermaidFile)
		return unwritable
	}
	return nil
}

func (c *Client) runDesignNPM(ctx context.Context, prefix string, log *os.File) error {
	for _, dir := range filepath.SplitList(c.getenv("PATH")) {
		if !filepath.IsAbs(dir) {
			continue
		}
		path := filepath.Join(dir, "npm")
		if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() || info.Mode()&0111 == 0 {
			continue
		}
		cmd := exec.CommandContext(ctx, path, "install", "--no-save", "--ignore-scripts", "--prefix", prefix, mermaidPackage)
		cmd.Dir, cmd.Env = prefix, c.env
		cmd.Stdout, cmd.Stderr = log, log
		cmd.WaitDelay = time.Second
		return cmd.Run()
	}
	_, _ = log.WriteString("design-kit: npm not found on PATH\n")
	return exec.ErrNotFound
}

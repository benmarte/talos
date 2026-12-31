package provider

import (
	"context"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"time"
)

func (c *Client) designServe(ctx context.Context, args []string, dry bool) ([]byte, error) {
	invalid := failure{1, "design-serve: exactly one port from 1024 to 65535 is required (got '" + strings.Join(args, " ") + "'); Usage: design-serve <port>"}
	if len(args) != 1 || len(args[0]) > 5 || !designNumber.MatchString(args[0]) {
		return nil, invalid
	}
	port, err := strconv.Atoi(args[0])
	if err != nil || port < 1024 || port > 65535 {
		return nil, invalid
	}
	if dry {
		return []byte("[dry-run] python3 -m http.server " + args[0] + " --bind 127.0.0.1 --directory .talos/design\n"), nil
	}
	missing := failure{1, "design-serve: .talos/design is missing or a symlink; nothing served"}
	root, err := os.OpenRoot(c.opts.Dir)
	if err != nil {
		return nil, missing
	}
	dir, err := designFolder(root, designDir, false)
	root.Close()
	if err != nil {
		return nil, missing
	}
	defer dir.Close()
	addr := "127.0.0.1:" + strconv.Itoa(port)
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp4", addr)
	if err != nil {
		return nil, failure{1, "design-serve: " + err.Error()}
	}
	server := &http.Server{Handler: designHandler(dir), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second}
	stop := context.AfterFunc(ctx, func() { server.Close() })
	defer stop()
	if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return nil, failure{1, "design-serve: " + err.Error()}
	}
	return nil, ctx.Err()
}

// http.FileServerFS opens index files itself. Apply the same no-link and
// regular-file requirements to those opens as to a direct request.
type designFS struct{ root *os.Root }

func (d designFS) Open(name string) (fs.File, error) {
	if !fs.ValidPath(name) || strings.ContainsAny(name, "\\\x00") {
		return nil, fs.ErrNotExist
	}
	dir := d.root
	if parent := path.Dir(name); parent != "." {
		var err error
		dir, err = designFolder(dir, parent, false)
		if err != nil {
			return nil, fs.ErrNotExist
		}
		defer dir.Close()
	}
	base := path.Base(name)
	info, err := dir.Lstat(base)
	if err != nil {
		return nil, fs.ErrNotExist
	}
	if info.IsDir() {
		child, err := designChild(dir, base, false)
		if err != nil {
			return nil, fs.ErrNotExist
		}
		defer child.Close()
		return child.Open(".")
	}
	f, err := designFile(dir, base, os.O_RDONLY)
	if err != nil {
		return nil, fs.ErrNotExist
	}
	return f, nil
}

func designHandler(dir *os.Root) http.Handler {
	files := designFS{dir}
	serve := http.FileServerFS(files)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		name := strings.TrimPrefix(r.URL.Path, "/")
		if name != "" && !fs.ValidPath(strings.TrimSuffix(name, "/")) {
			http.NotFound(w, r)
			return
		}
		// The designer often links index.html directly. Serve that path
		// without FileServer's automatic redirect to its parent directory.
		if path.Base(name) == "index.html" && !strings.HasSuffix(name, "/") {
			f, err := files.Open(name)
			if err != nil {
				http.NotFound(w, r)
				return
			}
			defer f.Close()
			info, err := f.Stat()
			if err != nil || info.IsDir() {
				http.NotFound(w, r)
				return
			}
			http.ServeContent(w, r, name, info.ModTime(), f.(*os.File))
			return
		}
		serve.ServeHTTP(w, r)
	})
}

// Package releasecheck finds the latest stable Talos release, at most once a
// day, and keeps the answer in a file under $TALOS_HOME that every dashboard of
// that home shares. It only reads: nothing here downloads or installs anything.
package releasecheck

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// URL is the one address that is ever asked: the public releases of Talos. The
// request carries no credentials, no query and nothing about the machine.
const URL = "https://api.github.com/repos/benmarte/talos/releases"

const (
	cacheFile = "release-check.json"
	interval  = 24 * time.Hour
	maxBody   = 4 << 20
)

// Checker asks for the releases and caches the answer. The zero value works
// apart from Home.
type Checker struct {
	Home    string           // $TALOS_HOME, where the cache lives
	URL     string           // default URL; the tests point it at a fixture
	Timeout time.Duration    // default 5 s
	Now     func() time.Time // default time.Now
	Enabled func() bool      // nil means enabled
}

type cached struct {
	CheckedAt time.Time `json:"checked_at"`
	Latest    string    `json:"latest"`
}

var (
	stable = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
	semver = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-([0-9A-Za-z.-]+))?$`)
)

func (c *Checker) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Checker) read() cached {
	var v cached
	if raw, err := os.ReadFile(filepath.Join(c.Home, cacheFile)); err == nil {
		json.Unmarshal(raw, &v)
	}
	if !stable.MatchString(v.Latest) {
		v.Latest = ""
	}
	return v
}

// Latest is the newest stable release the last check found, from the cache
// only. It never makes a request. ok is false when nothing is known.
func (c *Checker) Latest() (string, bool) {
	v := c.read()
	return v.Latest, v.Latest != ""
}

func (c *Checker) write(v cached) {
	raw, err := json.Marshal(v)
	if err != nil {
		return
	}
	tmp, err := os.CreateTemp(c.Home, cacheFile+".*")
	if err != nil {
		return
	}
	defer os.Remove(tmp.Name())
	_, werr := tmp.Write(raw)
	if cerr := tmp.Close(); werr == nil && cerr == nil && os.Chmod(tmp.Name(), 0o600) == nil {
		os.Rename(tmp.Name(), filepath.Join(c.Home, cacheFile))
	}
}

// Refresh asks for the releases when the cache is older than a day, and only
// then. The attempt is recorded before the request, so a second checker (or a
// failure) waits for the next day too; a failed check keeps what was known and
// never turns into "up to date".
func (c *Checker) Refresh(ctx context.Context) {
	if c.Home == "" || (c.Enabled != nil && !c.Enabled()) {
		return
	}
	prev := c.read()
	if at := prev.CheckedAt; !at.IsZero() && c.now().Sub(at) < interval && at.Sub(c.now()) < interval {
		return
	}
	prev.CheckedAt = c.now().UTC()
	c.write(prev)
	if tag := c.fetch(ctx); tag != "" {
		prev.Latest = tag
		c.write(prev)
	}
}

func (c *Checker) fetch(ctx context.Context) string {
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	url := c.URL
	if url == "" {
		url = URL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return ""
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	client := &http.Client{Timeout: timeout, Transport: &http.Transport{Proxy: http.ProxyFromEnvironment}}
	resp, err := client.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	var list []struct {
		Tag        string `json:"tag_name"`
		Draft      bool   `json:"draft"`
		Prerelease bool   `json:"prerelease"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(&list) != nil {
		return ""
	}
	best := ""
	for _, r := range list {
		if r.Draft || r.Prerelease || !stable.MatchString(r.Tag) {
			continue
		}
		if best == "" || Newer(best, r.Tag) {
			best = r.Tag
		}
	}
	return best
}

// Newer says whether latest is a later version than running, by semantic
// version precedence. Either one that is not vMAJOR.MINOR.PATCH[-pre] is not
// comparable, and nothing is newer than it.
func Newer(running, latest string) bool {
	a, b := semver.FindStringSubmatch(running), semver.FindStringSubmatch(latest)
	if a == nil || b == nil {
		return false
	}
	for i := 1; i <= 3; i++ {
		x, y := number(a[i]), number(b[i])
		if x != y {
			return y > x
		}
	}
	return precedes(a[4], b[4])
}

func number(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil {
		return 1 << 30
	}
	return n
}

// precedes: a version with a prerelease comes before the same one without.
func precedes(pre, other string) bool {
	switch {
	case pre == other:
		return false
	case other == "":
		return true
	case pre == "":
		return false
	}
	x, y := strings.Split(pre, "."), strings.Split(other, ".")
	for i := 0; i < len(x) && i < len(y); i++ {
		if x[i] == y[i] {
			continue
		}
		p, perr := strconv.Atoi(x[i])
		q, qerr := strconv.Atoi(y[i])
		switch {
		case perr == nil && qerr == nil:
			return p < q
		case perr == nil:
			return true
		case qerr == nil:
			return false
		}
		return x[i] < y[i]
	}
	return len(x) < len(y)
}

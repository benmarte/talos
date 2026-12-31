// Package attemptkey names the attempt marker of a fix round on a pull
// request, the same way for every VCS adapter (#1714).
//
// The key of a round on head SHA is "<stage>-<sha>". A crash replay of that
// round (a resumed round) reuses its key and is not counted again. A fresh
// round on a head that already had one is a new attempt: it gets
// "<stage>-<sha>.<n>" and is counted, so a new run on an unchanged head can
// never repeat the developer without spending the attempt budget.
package attemptkey

import (
	"strconv"
	"strings"
)

// Replay says that newest, the key of the newest attempt marker, records the
// round keyed base: base itself or a fresh round on the same head.
func Replay(newest, base string) bool {
	if newest == "" || base == "" {
		return false
	}
	if newest == base {
		return true
	}
	_, ok := suffix(newest, base)
	return ok
}

// Fresh is the key of a new round keyed base, given the newest marker's key.
func Fresh(newest, base string) string {
	if !Replay(newest, base) {
		return base
	}
	n, ok := suffix(newest, base)
	if !ok {
		n = 1
	}
	return base + "." + strconv.Itoa(n+1)
}

func suffix(key, base string) (int, bool) {
	rest, ok := strings.CutPrefix(key, base+".")
	if !ok || rest == "" || strings.TrimLeft(rest, "0123456789") != "" {
		return 0, false
	}
	n, err := strconv.Atoi(rest)
	return n, err == nil && n > 1
}

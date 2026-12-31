// Package releasecheck finds the latest stable Talos release (stub).
package releasecheck

import (
	"context"
	"net/http"
	"time"
)

const URL = ""

type Checker struct {
	Home    string
	URL     string
	Timeout time.Duration
	Now     func() time.Time
	Enabled func() bool
	Client  *http.Client
}

func Newer(running, latest string) bool        { return false }
func (c *Checker) Refresh(ctx context.Context) {}
func (c *Checker) Latest() (string, bool)      { return "", false }

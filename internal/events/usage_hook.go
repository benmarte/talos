package events

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// HookTranscript selects one transcript, never the parent session. The payload
// role gates the import; the transcript and its sidecar determine attribution.
func HookTranscript(ctx context.Context, in io.Reader) string {
	const limit = 1 << 20
	data, err := io.ReadAll(io.LimitReader(in, limit+1))
	if err != nil || len(data) > limit || ctx.Err() != nil {
		return ""
	}
	payload, ok := ParseRow(data)
	role, _ := payload.Text("agent_type")
	if !ok || !usageRoleName(strings.TrimPrefix(role, "talos:")) {
		return ""
	}
	expand := func(path string) string {
		if rest, ok := strings.CutPrefix(path, "~/"); ok {
			home, err := os.UserHomeDir()
			if err != nil {
				return ""
			}
			return filepath.Join(home, rest)
		}
		return path
	}
	if path, _ := payload.Text("agent_transcript_path"); path != "" {
		if !agentFile.MatchString(filepath.Base(path)) {
			return ""
		}
		return expand(path)
	}
	parent, _ := payload.Text("transcript_path")
	dir, ok := strings.CutSuffix(expand(parent), ".jsonl")
	if !ok || dir == "" {
		return ""
	}
	var files []string
	usageFiles(dir, 0, &files)
	id, _ := payload.Text("agent_id")
	var newest string
	var modified time.Time
	for _, path := range files {
		if ctx.Err() != nil {
			return ""
		}
		name := filepath.Base(path)
		if !agentFile.MatchString(name) {
			continue
		}
		if name == "agent-"+id+".jsonl" {
			return path
		}
		if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() && !info.ModTime().Before(modified) {
			// usageFiles returns lexical order, so the last tied path wins.
			newest, modified = path, info.ModTime()
		}
	}
	return newest
}

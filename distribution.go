package talos

import (
	"embed"
	"io/fs"
)

// Keep installer assets out of the per-inference scratch directory.
//
//go:embed agents/shipped-hashes.txt skills/pipeline/SKILL.md skills/pipeline/refs/*.md skills/setup/SKILL.md .claude-plugin/marketplace.json .claude-plugin/plugin.json hooks/hooks.json buzz-plugin/plugin.js buzz-plugin/manifest.template.json templates/mermaid/render.html templates/ci/*.yml templates/*.example talos.pipeline.json.example
var distribution embed.FS

// Distribution contains shipped integration assets, not user configuration.
func Distribution() fs.FS { return distribution }

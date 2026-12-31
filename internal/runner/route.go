package runner

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// Providers and route sources are closed words. A launch records one of each
// and never a URL, host, key, account, tenant, project or region.
const (
	ProviderAnthropic  = "anthropic"   // Claude with an Anthropic API key
	ProviderClaudePlan = "claude-plan" // Claude signed in, no key, and the launch's pool chose the plan
	// ProviderClaudeLogin is Claude signed in without a key and with no cloud or
	// gateway route: native Claude, whether a plan or a Console login is not known.
	ProviderClaudeLogin = "claude-login"
	ProviderGateway     = "gateway"
	ProviderBedrock     = "bedrock"
	ProviderVertex      = "vertex"
	ProviderFoundry     = "foundry"
	ProviderOpenAI      = "openai"
	ProviderGoogle      = "google"
	ProviderUnknown     = "unknown"

	RouteEnv     = "env"     // the process environment of the launch
	RouteProfile = "profile" // the --settings of the active or role profile
	RouteConfig  = "config"  // the --settings of the base configuration
	RouteDefault = "default" // nothing selected a route
)

// maxSettings bounds what is read of a --settings file.
const maxSettings = 256 << 10

// claudeSettings is what a claude launch's last --settings says about its route,
// read once. given: there is a --settings; ok: it was read and parsed, so its env
// counts. A FIFO, a device or a file over maxSettings is not read: ok is false.
type claudeSettings struct {
	env       map[string]string
	helper    bool // apiKeyHelper: a program gives the key
	given, ok bool
}

func readClaudeSettings(dir string, args []string) claudeSettings {
	raw := flagValue(args, "--settings")
	if raw == "" {
		return claudeSettings{}
	}
	out := claudeSettings{given: true}
	data := []byte(strings.TrimSpace(raw))
	if len(data) > 0 && data[0] != '{' {
		path := string(data)
		if !filepath.IsAbs(path) {
			path = filepath.Join(dir, path)
		}
		var err error
		if data, err = readBounded(path); err != nil {
			return out
		}
	}
	var file struct {
		Env    map[string]any `json:"env"`
		Helper any            `json:"apiKeyHelper"`
	}
	if len(data) > maxSettings || json.Unmarshal(data, &file) != nil {
		return out
	}
	out.ok, out.env = true, make(map[string]string, len(file.Env))
	for k, v := range file.Env {
		switch v := v.(type) {
		case string:
			out.env[k] = v
		case bool:
			if v {
				out.env[k] = "1"
			}
		case float64:
			if v != 0 {
				out.env[k] = "1"
			}
		}
	}
	if h, _ := file.Helper.(string); strings.TrimSpace(h) != "" {
		out.helper = true
	}
	return out
}

// readBounded reads a regular file of at most maxSettings without waiting: it
// is opened non-blocking and must be a regular file before and after the open.
func readBounded(path string) ([]byte, error) {
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() || info.Size() > maxSettings {
		return nil, os.ErrInvalid
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return nil, os.ErrInvalid
	}
	data, err := io.ReadAll(io.LimitReader(f, maxSettings+1))
	if err != nil || len(data) > maxSettings {
		return nil, os.ErrInvalid
	}
	return data, nil
}

// gatewayURL says whether a base URL names an endpoint that is not Anthropic's.
func gatewayURL(url string) bool {
	if _, rest, ok := strings.Cut(url, "://"); ok {
		url = rest
	}
	if end := strings.IndexAny(url, "/?"); end >= 0 {
		url = url[:end]
	}
	host, _, _ := strings.Cut(url[strings.LastIndexByte(url, '@')+1:], ":")
	return host != "" && !strings.EqualFold(host, "api.anthropic.com")
}

// Route says where one launch goes, from the exact environment the process
// gets and the arguments it is started with.
func (c Connection) Route(dir string, env []string) (provider, source string) {
	var settings map[string]string
	var claude claudeSettings
	if c.Runner == Claude {
		claude = readClaudeSettings(dir, c.Args) // the one read of a launch's settings
		settings = claude.env
	}
	from := RouteConfig
	if c.Profile != "" {
		from = RouteProfile
	}
	// The process environment wins over --settings, as claudeGateway does.
	value := func(name string) (string, string) {
		if v, ok := lookupEnv(env, name); ok && v != "" {
			return v, RouteEnv
		}
		return settings[name], from
	}
	on := func(name string) (bool, string) {
		v, src := value(name)
		v = strings.ToLower(strings.TrimSpace(v))
		return v != "" && v != "0" && v != "false", src
	}
	switch c.Runner {
	case Claude:
		if claude.given && !claude.ok {
			// Settings that cannot be read may hold any route: nothing is assumed.
			return ProviderUnknown, from
		}
		clouds := []struct{ flag, provider string }{{"CLAUDE_CODE_USE_BEDROCK", ProviderBedrock},
			{"CLAUDE_CODE_USE_VERTEX", ProviderVertex}, {"CLAUDE_CODE_USE_FOUNDRY", ProviderFoundry}}
		// What the process environment selects wins over any settings file.
		for _, want := range []string{RouteEnv, from} {
			for _, cloud := range clouds {
				if ok, src := on(cloud.flag); ok && src == want {
					return cloud.provider, src
				}
			}
		}
		if url, src := value("ANTHROPIC_BASE_URL"); url != "" && gatewayURL(url) {
			return ProviderGateway, src
		}
		if v, src := value("ANTHROPIC_AUTH_TOKEN"); v != "" {
			return ProviderUnknown, src // a bearer token does not say who issued it
		}
		if v, src := value("ANTHROPIC_API_KEY"); v != "" {
			return ProviderAnthropic, src
		}
		if claude.helper {
			return ProviderUnknown, from // a program gives a key that may be anybody's
		}
		// Nothing selected a route: native Claude by default, which is not confirmed.
		return ProviderClaudeLogin, RouteDefault
	case Codex:
		if v, src := value("OPENAI_BASE_URL"); v != "" {
			return ProviderGateway, src
		}
		for _, arg := range c.Args {
			if strings.Contains(arg, "model_provider") {
				return ProviderUnknown, from // a route that talos does not read
			}
		}
		return ProviderOpenAI, RouteDefault
	case Gemini:
		if ok, src := on("GOOGLE_GENAI_USE_VERTEXAI"); ok {
			return ProviderVertex, src
		}
		return ProviderGoogle, RouteDefault
	}
	return ProviderUnknown, RouteDefault
}

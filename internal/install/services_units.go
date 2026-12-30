package install

import (
	"fmt"
	"html"
	"path/filepath"
	"strconv"
	"strings"
)

// The dashboard's login service, shared by `talos ui --install-service`
// (cmd/talos/uiservice.go) and the upgrade from v0.29.0, so both write the
// same unit byte for byte and each recognizes what the other wrote.
const (
	DashboardLabel = "dev.talos.ui"     // launchd label and plist name
	DashboardUnit  = "talos-ui.service" // systemd --user unit
	// ServicePath is the whole PATH of a Talos login service: never the
	// installing shell's, which may hold relative or project entries.
	ServicePath = "/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
)

// DashboardService is the launchd plist (launchd true) or systemd --user unit
// that runs `exe ui --no-open --service` for the Talos home, with its output
// appended to home/logs/ui.log. fleet is an explicit TALOS_FLEET_DIR, or "".
func DashboardService(launchd bool, exe, home, fleet string) []byte {
	log := filepath.Join(home, "logs/ui.log")
	fleetKey, fleetLine := "", ""
	if fleet != "" {
		fleetKey = "<key>TALOS_FLEET_DIR</key><string>" + html.EscapeString(fleet) + "</string>"
	}
	if launchd {
		return fmt.Appendf(nil, `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>Label</key><string>%s</string>
<key>ProgramArguments</key><array><string>%s</string><string>ui</string><string>--no-open</string><string>--service</string></array>
<key>WorkingDirectory</key><string>/</string>
<key>EnvironmentVariables</key><dict><key>PATH</key><string>%s</string><key>TALOS_HOME</key><string>%s</string>%s</dict>
<key>RunAtLoad</key><true/>
<key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>
<key>Umask</key><integer>63</integer>
<key>StandardOutPath</key><string>%s</string>
<key>StandardErrorPath</key><string>%s</string>
</dict></plist>
`, DashboardLabel, html.EscapeString(exe), ServicePath, html.EscapeString(home), fleetKey, html.EscapeString(log), html.EscapeString(log))
	}
	quote := func(value string) string { return strconv.Quote(strings.ReplaceAll(value, "%", "%%")) }
	if fleet != "" {
		fleetLine = "Environment=" + quote("TALOS_FLEET_DIR="+fleet) + "\n"
	}
	command := quote(exe)
	if strings.Contains(exe, "$") {
		command = ":" + command // Disable systemd environment expansion for this command.
	}
	log = strings.ReplaceAll(log, "%", "%%")
	return fmt.Appendf(nil, `[Unit]
Description=Talos dashboard (talos ui)

[Service]
Type=simple
WorkingDirectory=/
Environment="PATH=%s"
Environment=%s
%sExecStart=%s ui --no-open --service
Restart=on-failure
UMask=0077
StandardOutput=append:%s
StandardError=append:%s

[Install]
WantedBy=default.target
`, ServicePath, quote("TALOS_HOME="+home), fleetLine, command, log, log)
}

// Package service renders and manages user service definitions.
package service

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Label is the launchd service identifier for goworker.
const Label = "io.github.nnull13.goworker"

// Unit describes the executable, state directory, and log for a user service.
// Path is the PATH of the daemon, where it finds the agent CLIs. A service
// manager's own is short and leaves out the directories of a user's login.
type Unit struct {
	Label, Executable, StateDir, LogPath, Path string
}

// searchPath keeps the usable directories of a PATH: absolute, printable and
// named once. An empty or relative entry would depend on the directory that
// the daemon runs in.
func searchPath(path string) string {
	var dirs []string
	for _, dir := range filepath.SplitList(path) {
		if filepath.IsAbs(dir) && validText(dir) && !slices.Contains(dirs, dir) {
			dirs = append(dirs, dir)
		}
	}
	return strings.Join(dirs, string(filepath.ListSeparator))
}

func (u Unit) validate() error {
	if u.Label == "" || strings.ContainsAny(u.Label, `/\`) || !validText(u.Label) {
		return fmt.Errorf("invalid service label %q", u.Label)
	}
	for _, field := range []struct{ name, path string }{
		{"executable", u.Executable}, {"state directory", u.StateDir}, {"log path", u.LogPath},
	} {
		if !filepath.IsAbs(field.path) || !validText(field.path) {
			return fmt.Errorf("service %s must be an absolute path without control characters: %q", field.name, field.path)
		}
	}
	return nil
}

func validText(s string) bool {
	return utf8.ValidString(s) && strings.IndexFunc(s, func(r rune) bool {
		return unicode.IsControl(r) || r == '\ufffe' || r == '\uffff'
	}) < 0
}

// Launchd renders a LaunchAgent property list for u.
func Launchd(u Unit) ([]byte, error) {
	if err := u.validate(); err != nil {
		return nil, err
	}
	const plist = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>%s</string>
  <key>ProgramArguments</key>
  <array>
    <string>%s</string>
    <string>--state-dir</string>
    <string>%s</string>
    <string>serve</string>
  </array>
  <key>EnvironmentVariables</key>
  <dict>
    <key>PATH</key>
    <string>%s</string>
  </dict>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <dict>
    <key>SuccessfulExit</key>
    <false/>
  </dict>
  <key>StandardOutPath</key>
  <string>%s</string>
  <key>StandardErrorPath</key>
  <string>%s</string>
  <key>ProcessType</key>
  <string>Background</string>
</dict>
</plist>
`
	values := make([]any, 0, 6)
	for _, value := range []string{u.Label, u.Executable, u.StateDir, searchPath(u.Path), u.LogPath, u.LogPath} {
		var escaped bytes.Buffer
		if err := xml.EscapeText(&escaped, []byte(value)); err != nil {
			return nil, fmt.Errorf("escape plist value: %w", err)
		}
		values = append(values, escaped.String())
	}
	return fmt.Appendf(nil, plist, values...), nil
}

// Systemd renders the goworker.service user unit for u.
func Systemd(u Unit) ([]byte, error) {
	if err := u.validate(); err != nil {
		return nil, err
	}
	for _, path := range []string{u.Executable, u.StateDir, u.LogPath} {
		if strings.Contains(path, "%") {
			return nil, fmt.Errorf("systemd does not support %% in service paths: %q", path)
		}
	}
	if strings.HasSuffix(u.LogPath, " ") || strings.HasSuffix(u.LogPath, `\`) {
		return nil, fmt.Errorf("systemd log path cannot end in a space or backslash: %q", u.LogPath)
	}
	const unit = `[Unit]
Description=GoWorkerAI daemon
StartLimitIntervalSec=0

[Service]
Environment="PATH=%s"
ExecStart=:"%s" --state-dir "%s" serve
KillMode=mixed
Restart=on-failure
RestartSec=5
StandardOutput=append:%s
StandardError=append:%s

[Install]
WantedBy=default.target
`
	// A full disk or another lasting failure must not stop the retries, and only
	// the daemon gets the stop signal: it ends its agents itself. The colon
	// disables environment substitution, including ${...} in paths.
	escape := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	path := strings.ReplaceAll(escape.Replace(searchPath(u.Path)), "%", "%%")
	return fmt.Appendf(nil, unit, path, escape.Replace(u.Executable), escape.Replace(u.StateDir), u.LogPath, u.LogPath), nil
}

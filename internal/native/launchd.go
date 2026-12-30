//go:build darwin

package native

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// AgentLabel is the LaunchAgent that runs the native model runtime.
const AgentLabel = "io.hobkeep.native"

// AgentPath is the LaunchAgent's plist.
func AgentPath() (string, error) {
	h, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(h, "Library", "LaunchAgents", AgentLabel+".plist"), nil
}

// StartAgent writes the LaunchAgent that runs `exe native serve --root
// root`, logging to logFile, and (re)starts it. launchd restarts it if it
// exits, and starts it at login.
func StartAgent(ctx context.Context, exe, root, logFile string) error {
	p, err := AgentPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	esc := func(s string) string {
		var b bytes.Buffer
		_ = xml.EscapeText(&b, []byte(s))
		return b.String()
	}
	var args string
	for _, a := range []string{exe, "native", "serve", "--root", root} {
		args += "\t\t<string>" + esc(a) + "</string>\n"
	}
	plist := `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>` + AgentLabel + `</string>
	<key>ProgramArguments</key>
	<array>
` + args + `	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<true/>
	<key>ThrottleInterval</key>
	<integer>10</integer>
	<key>Umask</key>
	<integer>63</integer>
	<key>StandardOutPath</key>
	<string>` + esc(logFile) + `</string>
	<key>StandardErrorPath</key>
	<string>` + esc(logFile) + `</string>
</dict>
</plist>
`
	if err := os.WriteFile(p, []byte(plist), 0o600); err != nil {
		return err
	}
	dom := "gui/" + strconv.Itoa(os.Getuid())
	_ = launchctl(ctx, "bootout", dom+"/"+AgentLabel) // an older one, if any
	// bootout returns before the job is gone; bootstrap fails until it is.
	var last error
	for range 20 {
		if last = launchctl(ctx, "bootstrap", dom, p); last == nil {
			return nil
		}
		time.Sleep(250 * time.Millisecond)
	}
	return fmt.Errorf("starting the model runtime's LaunchAgent: %w", last)
}

// StopAgent stops the LaunchAgent and removes its plist.
func StopAgent(ctx context.Context) error {
	p, err := AgentPath()
	if err != nil {
		return err
	}
	_ = launchctl(ctx, "bootout", "gui/"+strconv.Itoa(os.Getuid())+"/"+AgentLabel)
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func launchctl(ctx context.Context, args ...string) error {
	out, err := exec.CommandContext(ctx, "/bin/launchctl", args...).CombinedOutput() // #nosec G204 -- fixed program, our own arguments
	if err != nil {
		return fmt.Errorf("launchctl %s: %w: %s", args[0], err, bytes.TrimSpace(out))
	}
	return nil
}

// AgentState is the LaunchAgent's state as launchd reports it: "running",
// another launchd state, or "" when it is not loaded.
func AgentState(ctx context.Context) string {
	out, err := exec.CommandContext(ctx, "/bin/launchctl", "print", "gui/"+strconv.Itoa(os.Getuid())+"/"+AgentLabel).Output() // #nosec G204 -- fixed program and label
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(out), "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), " = "); ok && k == "state" {
			return v
		}
	}
	return "unknown"
}

// Agent is the LaunchAgent as uninstall sees it.
type Agent struct{}

// Installed reports whether the plist exists or the agent is loaded.
func (Agent) Installed(ctx context.Context) bool {
	if p, err := AgentPath(); err == nil {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	return AgentState(ctx) != ""
}

// Remove stops the agent and deletes its plist.
func (Agent) Remove(ctx context.Context) error { return StopAgent(ctx) }

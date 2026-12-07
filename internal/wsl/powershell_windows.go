//go:build windows

package wsl

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// SystemPowerShell runs Windows PowerShell from System32 by absolute path,
// never from PATH, with no profile.
type SystemPowerShell struct{}

// Run runs script with a 2-minute limit.
func (SystemPowerShell) Run(ctx context.Context, script string) ([]byte, error) {
	root := os.Getenv("SystemRoot")
	if root == "" || !filepath.IsAbs(root) {
		root = `C:\Windows`
	}
	exe := filepath.Join(root, "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", script) // #nosec G204 -- fixed executable; scripts are constants or built from validated values
	out, err := cmd.Output()
	if err != nil {
		var msg string
		if ee, ok := err.(*exec.ExitError); ok {
			msg = strings.TrimSpace(string(ee.Stderr))
		}
		return out, fmt.Errorf("powershell: %w %s", err, msg)
	}
	return out, nil
}

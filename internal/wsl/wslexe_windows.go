//go:build windows

package wsl

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

// SystemWSL runs wsl.exe from System32 by absolute path, never from PATH.
type SystemWSL struct{}

// Run runs wsl.exe with a 15-minute limit (an import unpacks the image).
func (SystemWSL) Run(ctx context.Context, args ...string) ([]byte, error) {
	root := os.Getenv("SystemRoot")
	if root == "" || !filepath.IsAbs(root) {
		root = `C:\Windows`
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(root, "System32", "wsl.exe"), args...) // #nosec G204 -- fixed executable; arguments are constants or validated paths
	return cmd.CombinedOutput()
}

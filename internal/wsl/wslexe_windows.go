//go:build windows

package wsl

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

// SystemWSL runs wsl.exe from System32 by absolute path, never from PATH.
type SystemWSL struct{}

// Run runs wsl.exe with a 15-minute limit (an import unpacks the image).
func (SystemWSL) Run(ctx context.Context, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, wslExe(), args...) // #nosec G204 -- fixed executable; arguments are constants or validated paths
	// Once the time is up, do not wait for a child that still holds the pipe.
	cmd.WaitDelay = 5 * time.Second
	return cmd.CombinedOutput()
}

func wslExe() string {
	root := os.Getenv("SystemRoot")
	if root == "" || !filepath.IsAbs(root) {
		root = `C:\Windows`
	}
	return filepath.Join(root, "System32", "wsl.exe")
}

// Attach runs wsl.exe with the given input and output.
func (SystemWSL) Attach(ctx context.Context, in io.Reader, out, errOut io.Writer, args ...string) error {
	cmd := exec.CommandContext(ctx, wslExe(), args...) // #nosec G204 -- fixed executable; runs a fixed program in the distro, no shell
	cmd.Stdin, cmd.Stdout, cmd.Stderr = in, out, errOut
	return cmd.Run()
}

// createNoWindow is CREATE_NO_WINDOW: a console that is never shown, and
// that does not close with the caller's.
const createNoWindow = 0x08000000

// Background starts wsl.exe hidden, in its own process group so Ctrl+C in
// the caller's console does not reach it.
func (SystemWSL) Background(args ...string) error {
	cmd := exec.Command(wslExe(), args...) // #nosec G204 -- fixed executable and arguments
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow | syscall.CREATE_NEW_PROCESS_GROUP}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

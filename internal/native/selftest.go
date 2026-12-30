//go:build !windows

package native

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// SelfTest runs exe (a hobkeep binary that answers "native probe") inside
// profile, with a secret file in secretDir, and fails unless the sandbox
// blocks the way out, names and the file, and lets loopback through. It
// runs before every start: a sandbox that macOS silently stopped
// enforcing must not go unnoticed.
func SelfTest(ctx context.Context, profile, exe, secretDir string, args ...string) error {
	exe, err := filepath.Abs(exe)
	if err != nil {
		return err
	}
	exe = realPath(exe)
	if strings.ContainsAny(exe, "\"\\") {
		return fmt.Errorf("sandbox self-test: unusable path %q", exe)
	}
	f, err := os.CreateTemp(secretDir, ".sandbox-probe-*")
	if err != nil {
		return err
	}
	secret := f.Name()
	_, _ = f.WriteString("not for the runtime\n")
	_ = f.Close()
	defer os.Remove(secret)
	pf, err := os.CreateTemp("", "hobkeep-probe-*.sb")
	if err != nil {
		return err
	}
	defer os.Remove(pf.Name())
	_, err = pf.WriteString(profile + "\n(allow process-exec (literal \"" + exe + "\"))\n(allow file-read* (literal \"" + exe + "\"))\n")
	if cerr := pf.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	a := append([]string{"-f", pf.Name(), exe}, args...)
	a = append(a, secret, ln.Addr().String())
	// #nosec G204 -- fixed program; hobkeep's own binary and files
	cmd := exec.CommandContext(ctx, SandboxExec, a...)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=/var/empty"}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("sandbox self-test did not run: %v %s", err, strings.TrimSpace(stderr.String()))
	}
	var cs []Check
	if err := json.Unmarshal(out, &cs); err != nil {
		return fmt.Errorf("sandbox self-test: %w", err)
	}
	return Judge(cs)
}

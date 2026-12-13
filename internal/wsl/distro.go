package wsl

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"unicode/utf16"

	"github.com/hobkeep/hobkeep/internal/manifest"
)

// WSL runs wsl.exe with an argument list (never through a shell).
type WSL interface {
	Run(ctx context.Context, args ...string) ([]byte, error)
}

// AttrInstallDir is the manifest attribute naming the distro's folder.
const AttrInstallDir = "install_dir"

// ErrDistroExists means a distro named hobkeep is already registered.
var ErrDistroExists = errors.New("a WSL distro named " + DistroName + " already exists")

// decodeWSL turns wsl.exe output into text: wsl.exe writes UTF-16LE to a
// pipe for most commands.
func decodeWSL(b []byte) string {
	if len(b) >= 2 && len(b)%2 == 0 && strings.Contains(string(b), "\x00") {
		u := make([]uint16, 0, len(b)/2)
		for i := 0; i+1 < len(b); i += 2 {
			u = append(u, uint16(b[i])|uint16(b[i+1])<<8)
		}
		return strings.TrimPrefix(string(utf16.Decode(u)), "\ufeff")
	}
	return string(b)
}

// Installed reports whether a distro named hobkeep is registered.
func Installed(ctx context.Context, w WSL) (bool, error) {
	out, err := w.Run(ctx, "--list", "--quiet")
	if err != nil {
		// With no distros at all, wsl --list exits non-zero.
		if strings.Contains(strings.ToLower(decodeWSL(out)), "no installed distributions") {
			return false, nil
		}
		return false, fmt.Errorf("wsl --list: %w", err)
	}
	for _, l := range strings.Split(decodeWSL(out), "\n") {
		if strings.EqualFold(strings.TrimSpace(l), DistroName) {
			return true, nil
		}
	}
	return false, nil
}

// Running reports whether the hobkeep distro runs, without starting it.
func Running(ctx context.Context, w WSL) (bool, error) {
	out, err := w.Run(ctx, "--list", "--running", "--quiet")
	if err != nil {
		// With none running, wsl exits non-zero and says so in the user's
		// language.
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return false, nil
		}
		return false, fmt.Errorf("wsl --list --running: %w", err)
	}
	for _, l := range strings.Split(decodeWSL(out), "\n") {
		if strings.EqualFold(strings.TrimSpace(l), DistroName) {
			return true, nil
		}
	}
	return false, nil
}

// Import creates the hobkeep distro from a tarball, as WSL 2, with its
// disk in installDir. The tarball is checked against the pin compiled
// into this binary first; a mismatch imports nothing. The import is
// recorded in the manifest before it runs, so an interrupted import is
// still undone by uninstall.
func Import(ctx context.Context, w WSL, man *manifest.Manifest, installDir, tarball string, pin RootfsPin) error {
	args, err := ImportArgs(installDir, tarball)
	if err != nil {
		return err
	}
	if err := VerifyRootfs(tarball, pin); err != nil {
		return err
	}
	exists, err := Installed(ctx, w)
	if err != nil {
		return err
	}
	if exists {
		return ErrDistroExists
	}
	return man.Record(manifest.KindWSLDistro, DistroName, map[string]string{AttrInstallDir: installDir}, func() error {
		if out, err := w.Run(ctx, args...); err != nil {
			return fmt.Errorf("wsl --import: %w: %s", err, strings.TrimSpace(decodeWSL(out)))
		}
		return nil
	})
}

// Unregister removes the hobkeep distro and its disk. It only ever names
// the hobkeep distro.
func Unregister(ctx context.Context, w WSL) error {
	if out, err := w.Run(ctx, "--unregister", DistroName); err != nil {
		return fmt.Errorf("wsl --unregister: %w: %s", err, strings.TrimSpace(decodeWSL(out)))
	}
	return nil
}

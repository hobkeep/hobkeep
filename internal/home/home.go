// Package home defines the hobkeep directory: where config, secrets, state,
// the install manifest and (by default) models live.
package home

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// EnvHome overrides the hobkeep directory.
const EnvHome = "HOBKEEP_HOME"

// MarkerFile identifies a directory hobkeep created. Uninstall refuses to
// delete a directory whose marker is missing or names another install.
const MarkerFile = ".hobkeep-owned"

// Layout is the hobkeep directory tree.
type Layout struct {
	Root      string
	Config    string
	Secrets   string
	State     string
	Logs      string
	Models    string
	Backups   string
	Manifest  string
	InstallID string
}

// Default returns the hobkeep directory for the current user:
// $HOBKEEP_HOME, else $XDG_DATA_HOME/hobkeep or ~/.local/share/hobkeep on
// Linux, ~/Library/Application Support/hobkeep on macOS, and
// %LocalAppData%\hobkeep on Windows.
func Default() (string, error) {
	if p := os.Getenv(EnvHome); p != "" {
		if !filepath.IsAbs(p) {
			return "", fmt.Errorf("%s must be an absolute path", EnvHome)
		}
		return filepath.Clean(p), nil
	}
	switch runtime.GOOS {
	case "windows":
		if d := os.Getenv("LOCALAPPDATA"); d != "" {
			return filepath.Join(d, "hobkeep"), nil
		}
	case "darwin":
		if h, err := os.UserHomeDir(); err == nil {
			return filepath.Join(h, "Library", "Application Support", "hobkeep"), nil
		}
	default:
		if d := os.Getenv("XDG_DATA_HOME"); d != "" && filepath.IsAbs(d) {
			return filepath.Join(d, "hobkeep"), nil
		}
		if h, err := os.UserHomeDir(); err == nil {
			return filepath.Join(h, ".local", "share", "hobkeep"), nil
		}
	}
	return "", errors.New("cannot determine the hobkeep directory; set " + EnvHome)
}

// At returns the layout rooted at root without touching the disk.
func At(root string) Layout {
	return Layout{
		Root:     root,
		Config:   filepath.Join(root, "config"),
		Secrets:  filepath.Join(root, "secrets"),
		State:    filepath.Join(root, "state"),
		Logs:     filepath.Join(root, "logs"),
		Models:   filepath.Join(root, "models"),
		Backups:  filepath.Join(root, "backups"),
		Manifest: filepath.Join(root, "manifest.jsonl"),
	}
}

// Subdirs lists the directories Ensure creates, in creation order.
func (l Layout) Subdirs() []string {
	return []string{l.Config, l.Secrets, l.State, l.Logs, l.Models, l.Backups}
}

// ReadInstallID returns the install ID recorded in dir's marker file.
func ReadInstallID(dir string) (string, error) {
	b, err := os.ReadFile(filepath.Join(dir, MarkerFile)) // #nosec G304 -- fixed file name inside a known directory
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(string(b))
	if len(id) != 32 {
		return "", fmt.Errorf("%s: malformed marker", dir)
	}
	return id, nil
}

// NewInstallID returns a random install identifier.
func NewInstallID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// WriteMarker marks dir as created by the install with the given ID.
func WriteMarker(dir, installID string) error {
	return os.WriteFile(filepath.Join(dir, MarkerFile), []byte(installID+"\n"), 0o600)
}

// CheckPrivate verifies dir is a real directory (not a symlink) that only
// the owner can access.
func CheckPrivate(dir string) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if fi.Mode()&fs.ModeSymlink != 0 || !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%s has permissions %v; expected 0700", dir, fi.Mode().Perm())
	}
	return nil
}

// EdgeDir holds hobkeep-edge's runtime inputs. The directory, not a single
// file, is bind-mounted read-only into the edge container, so atomic
// replacement (a new inode) is visible inside.
func (l Layout) EdgeDir() string { return filepath.Join(l.State, "edge") }

// EdgeKeys is the per-app API key store (hashes only).
func (l Layout) EdgeKeys() string { return filepath.Join(l.EdgeDir(), "keys.json") }

// EdgePause exists while game mode is on. The edge refuses model requests
// as long as it does.
func (l Layout) EdgePause() string { return filepath.Join(l.EdgeDir(), "paused.json") }

// EdgeLoad is the engine's latest sample of how busy the machine is, for
// the edge's metrics.
func (l Layout) EdgeLoad() string { return filepath.Join(l.EdgeDir(), "load.json") }

// EgressLogs holds the egress event log. hobkeep-dns mounts it read-write;
// nothing else in the stack mounts it.
func (l Layout) EgressLogs() string { return filepath.Join(l.Logs, "egress") }

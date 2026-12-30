package cli

import (
	"context"
	"fmt"
	"html"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"time"
)

// EnvNoBrowser, set to 1, keeps hobkeep from opening pages in the browser.
const EnvNoBrowser = "HOBKEEP_NO_BROWSER"

// browserOpener is the program that opens a page in the user's browser,
// or "" when there is no browser to open: not a person at a desktop
// terminal (piped output, SSH, CI), or no desktop.
func browserOpener(tty bool, getenv func(string) string) string {
	if !tty || getenv(EnvNoBrowser) == "1" || getenv("CI") != "" {
		return ""
	}
	for _, k := range []string{"SSH_CONNECTION", "SSH_CLIENT", "SSH_TTY"} {
		if getenv(k) != "" {
			return ""
		}
	}
	switch runtime.GOOS {
	case "darwin":
		return "/usr/bin/open"
	case "linux":
		if getenv("DISPLAY") == "" && getenv("WAYLAND_DISPLAY") == "" {
			return ""
		}
		for _, p := range []string{"/usr/bin/xdg-open", "/usr/local/bin/xdg-open"} {
			if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() {
				return p
			}
		}
	}
	return ""
}

// openPage opens url with opener. A url with a secret in it (the
// dashboard's one-time link) must not go on a command line, which other
// users of the machine can read: it goes in a page only this user can
// read, which sends the browser on and is removed when ctx ends or after
// a minute.
func openPage(ctx context.Context, opener, url string, secret bool) error {
	target := url
	if secret {
		dir, err := os.MkdirTemp("", "hobkeep-open-")
		if err != nil {
			return err
		}
		go func() {
			select {
			case <-ctx.Done():
			case <-time.After(time.Minute):
			}
			_ = os.RemoveAll(dir)
		}()
		target = filepath.Join(dir, "open.html")
		page := "<!doctype html><meta charset=utf-8><meta name=referrer content=no-referrer>" +
			"<title>hobkeep</title><script>location.replace(" + strconv.Quote(url) + ")</script>" +
			"<a href=\"" + html.EscapeString(url) + "\">Open the hobkeep dashboard</a>"
		if err := os.WriteFile(target, []byte(page), 0o600); err != nil {
			return err
		}
	}
	cmd := exec.CommandContext(ctx, opener, target) // #nosec G204 -- a fixed opener; the target is our own URL or file
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, io.Discard, io.Discard
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("opening the browser: %w", err)
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

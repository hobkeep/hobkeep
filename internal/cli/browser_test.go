package cli

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestBrowserOpenerOnlyForAPersonAtADesktop(t *testing.T) {
	env := func(kv ...string) func(string) string {
		m := map[string]string{}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return func(k string) string { return m[k] }
	}
	// Not a terminal: never.
	if got := browserOpener(false, env("DISPLAY", ":0")); got != "" {
		t.Fatalf("piped output: %q", got)
	}
	for _, e := range [][]string{{"SSH_CONNECTION", "1 2 3 4"}, {"SSH_TTY", "/dev/pts/1"}, {"CI", "true"}, {EnvNoBrowser, "1"}} {
		if got := browserOpener(true, env(append(e, "DISPLAY", ":0")...)); got != "" {
			t.Errorf("%v: %q", e, got)
		}
	}
	if runtime.GOOS == "darwin" {
		if got := browserOpener(true, env()); got != "/usr/bin/open" {
			t.Errorf("mac desktop: %q", got)
		}
	}
	if runtime.GOOS == "linux" {
		if got := browserOpener(true, env()); got != "" {
			t.Errorf("linux with no display: %q", got)
		}
	}
}

// The one-time link goes in a private page, never on the command line.
func TestOpenPageKeepsTheSecretOffTheCommandLine(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in opener is a shell script; hobkeep opens no browser on Windows")
	}
	dir := t.TempDir()
	args := filepath.Join(dir, "args")
	opener := filepath.Join(dir, "opener")
	if err := os.WriteFile(opener, []byte("#!/bin/sh\necho \"$@\" > "+args+"\ncat \"$1\" >> "+args+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	const link = "http://127.0.0.1:1234/#SECRET-token"
	if err := openPage(ctx, opener, link, true); err != nil {
		t.Fatal(err)
	}
	var b []byte
	for range 50 {
		if b, _ = os.ReadFile(args); strings.Contains(string(b), "</a>") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	first, page, _ := strings.Cut(string(b), "\n")
	if strings.Contains(first, "SECRET") || !strings.HasSuffix(first, "open.html") {
		t.Fatalf("command line: %q", first)
	}
	if !strings.Contains(page, `location.replace("`+link+`")`) {
		t.Fatalf("page: %q", page)
	}
	fi, err := os.Stat(first)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("page file: %v %v", fi, err)
	}
	cancel()
	for range 50 {
		if _, err := os.Stat(first); os.IsNotExist(err) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("page not removed")
}

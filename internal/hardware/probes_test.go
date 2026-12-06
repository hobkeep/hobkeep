package hardware

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestResolveIgnoresRelativeAndMissingPaths(t *testing.T) {
	dir := t.TempDir()
	tool := filepath.Join(dir, "tool")
	if err := os.WriteFile(tool, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r := ExecRunner{}
	p := Probe{ID: "x", Paths: []string{"tool", filepath.Join(dir, "missing"), dir, tool}}
	got, err := r.resolve(p)
	if err != nil || got != tool {
		t.Fatalf("resolve = %q, %v; want %q (relative names, missing files and dirs skipped)", got, err, tool)
	}
	_, err = r.resolve(Probe{ID: "y", Paths: []string{"nvidia-smi"}})
	if !errors.Is(err, ErrProbeUnavailable) {
		t.Fatalf("relative-only probe: %v", err)
	}
}

func TestEveryProbeUsesAbsolutePaths(t *testing.T) {
	for _, goos := range []string{"linux", "darwin", "windows"} {
		for _, p := range probesFor(goos, true) {
			for _, path := range p.Paths {
				if !strings.HasPrefix(path, "/") && !strings.HasPrefix(path, `C:\`) {
					t.Errorf("%s: %q is not absolute", p.ID, path)
				}
			}
		}
	}
}

func TestCappedBuffer(t *testing.T) {
	b := &cappedBuffer{max: 4}
	if n, err := b.Write([]byte("abcdef")); n != 6 || err != nil {
		t.Fatalf("Write = %d, %v", n, err)
	}
	if !b.overflow || b.String() != "abcd" {
		t.Fatalf("overflow=%v buf=%q", b.overflow, b.String())
	}
}

func TestExecRunnerRunsRealTool(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX tool")
	}
	p := Probe{ID: "echo", Paths: []string{"/bin/echo", "/usr/bin/echo"}, Args: []string{"$HOME", ";", "id"}}
	out, err := ExecRunner{}.Run(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	// No shell: metacharacters are passed through literally, never expanded.
	if got := strings.TrimSpace(string(out)); got != "$HOME ; id" {
		t.Fatalf("got %q", got)
	}
}

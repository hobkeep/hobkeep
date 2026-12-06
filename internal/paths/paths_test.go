package paths

import (
	"path/filepath"
	"testing"
)

func TestSocketPathEnvOverride(t *testing.T) {
	want := filepath.Join(t.TempDir(), "x.sock")
	t.Setenv(EnvSocket, want)
	got, err := SocketPath()
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("SocketPath() = %q, want %q", got, want)
	}
}

func TestSocketPathDefault(t *testing.T) {
	t.Setenv(EnvSocket, "")
	got, err := SocketPath()
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(got) != socketName || filepath.Base(filepath.Dir(got)) != "hobkeep" {
		t.Fatalf("unexpected default socket path %q", got)
	}
}

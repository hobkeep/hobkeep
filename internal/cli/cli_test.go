package cli

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hobkeep/hobkeep/internal/buildinfo"
)

var testInfo = buildinfo.Info{Version: "v0.0.0-test", Commit: "abc123", GoVersion: "go-test", Platform: "test/test"}

func run(t *testing.T, args ...string) string {
	t.Helper()
	cmd := NewRootCmd(testInfo)
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("hobkeep %v: %v\n%s", args, err, out.String())
	}
	return out.String()
}

func TestVersionClientOnly(t *testing.T) {
	out := run(t, "version", "--client")
	if !strings.HasPrefix(out, "hobkeep v0.0.0-test\n") {
		t.Fatalf("unexpected output:\n%s", out)
	}
	if !strings.Contains(out, "abc123") || strings.Contains(out, "engine:") {
		t.Fatalf("unexpected output:\n%s", out)
	}
}

func TestVersionReportsEngineNotRunning(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "none.sock")
	out := run(t, "--socket", sock, "version")
	if !strings.Contains(out, "engine:   not running") {
		t.Fatalf("unexpected output:\n%s", out)
	}
}

func TestVersionJSON(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "none.sock")
	var got versionOutput
	if err := json.Unmarshal([]byte(run(t, "--socket", sock, "version", "--json")), &got); err != nil {
		t.Fatal(err)
	}
	if got.Client != testInfo || got.Engine != nil || got.EngineError != "not running" {
		t.Fatalf("unexpected JSON: %+v", got)
	}
}

func TestRootWithoutTerminalPrintsHelp(t *testing.T) {
	if out := run(t); !strings.Contains(out, "Usage:") {
		t.Fatalf("expected help, got:\n%s", out)
	}
}

package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/hobkeep/hobkeep/internal/chats"
	"github.com/hobkeep/hobkeep/internal/home"
	"github.com/hobkeep/hobkeep/internal/install"
	"github.com/hobkeep/hobkeep/internal/uninstall"
)

func init() {
	// Never let CLI tests reach a real Docker daemon: uninstall deletes
	// hobkeep-labelled objects it finds there.
	findDocker = func(context.Context) (uninstall.Docker, error) { return nil, errors.New("docker disabled in tests") }
}

func TestUninstallNeedsConfirmation(t *testing.T) {
	t.Setenv(home.EnvHome, filepath.Join(t.TempDir(), "hobkeep"))
	cmd := NewRootCmd(testInfo)
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"uninstall"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("want a refusal without --yes, got %v", err)
	}
}

func TestUninstallDryRunThenReal(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "hobkeep")
	t.Setenv(home.EnvHome, dir)
	_, m, err := install.PrepareHome(dir)
	if err != nil {
		t.Fatal(err)
	}
	_ = m.Close()

	out := run(t, "uninstall", "--dry-run")
	if !strings.Contains(out, "dry run") || !strings.Contains(out, "would remove") {
		t.Fatalf("dry run output:\n%s", out)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatal("dry run removed the directory")
	}
	report := filepath.Join(t.TempDir(), "report.txt")
	out = run(t, "uninstall", "--yes", "--report", report)
	if !strings.Contains(out, "Complete") {
		t.Fatalf("output:\n%s", out)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("directory still there: %v", err)
	}
	if b, err := os.ReadFile(report); err != nil || !strings.Contains(string(b), "Removed") {
		t.Fatalf("report file: %v\n%s", err, b)
	}
}

func TestUninstallReportMustBeOutsideHome(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "hobkeep")
	t.Setenv(home.EnvHome, dir)
	cmd := NewRootCmd(testInfo)
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs([]string{"uninstall", "--yes", "--report", filepath.Join(dir, "r.txt")})
	if err := cmd.Execute(); err == nil {
		t.Fatal("report inside the hobkeep directory must be refused")
	}
}

func TestUninstallAndChats(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "hobkeep")
	t.Setenv(home.EnvHome, dir)
	report := filepath.Join(t.TempDir(), "report")
	for i, tc := range []struct {
		args []string
		say  string
		kept bool
	}{
		{[]string{"--dry-run"}, "Would delete your chats", true},
		{[]string{"--yes", "--keep-data"}, "Kept your chats", true},
		{[]string{"--yes"}, "Deleted your chats", false},
	} {
		_, m, err := install.PrepareHome(dir)
		if err != nil {
			t.Fatal(err)
		}
		_ = m.Close()
		if err := chats.At(dir+"-chats").Put(strings.Repeat("a", 32), chats.Chat{}); err != nil {
			t.Fatal(err)
		}
		if out := run(t, append([]string{"uninstall", "--report", report + strconv.Itoa(i)}, tc.args...)...); !strings.Contains(out, tc.say) {
			t.Errorf("%v:\n%s", tc.args, out)
		}
		if _, err := os.Stat(dir + "-chats"); (err == nil) != tc.kept {
			t.Errorf("%v: %v", tc.args, err)
		}
	}
}

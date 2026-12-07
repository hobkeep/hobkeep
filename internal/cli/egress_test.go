package cli

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/hobkeep/hobkeep/internal/egress"
)

func TestEgressWatchOnce(t *testing.T) {
	dir := t.TempDir()
	old := egressDir
	egressDir = func() (string, error) { return dir, nil }
	t.Cleanup(func() { egressDir = old })

	l, err := egress.OpenLog(dir, egress.SourceDNS)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	_ = l.Append(egress.Event{Time: now, Client: "probe", Dest: "evil\x1b[31m.example", QType: "A", Decision: egress.Denied, Rule: "dns-not-allowlisted"})
	_ = l.Append(egress.Event{Time: now, Client: "open-webui", Dest: "litellm", QType: "A", Decision: egress.Allowed, Rule: "dns-allowlisted"})
	_ = l.Append(egress.Event{Time: now.Add(-3 * time.Hour), Client: "old", Dest: "old.example", Decision: egress.Denied, Rule: "r"})
	l.Close()

	out, _, err := runCLI(t, "egress", "watch", "--follow=false")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `evil\x1b[31m.example`) || strings.Contains(out, "\x1b") {
		t.Fatalf("escape not neutralised: %q", out)
	}
	if strings.Contains(out, "litellm") || strings.Contains(out, "old.example") {
		t.Fatalf("filters not applied:\n%s", out)
	}
	out, _, _ = runCLI(t, "egress", "watch", "--follow=false", "--all", "--since", "0")
	if !strings.Contains(out, "litellm") || !strings.Contains(out, "old.example") {
		t.Fatalf("--all --since 0:\n%s", out)
	}
}

func runCLI(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	cmd := NewRootCmd(testInfo)
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	cmd.SetIn(strings.NewReader(""))
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), errOut.String(), err
}

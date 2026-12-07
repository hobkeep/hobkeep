package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hobkeep/hobkeep/internal/home"
	"github.com/hobkeep/hobkeep/internal/manifest"
	"github.com/hobkeep/hobkeep/internal/wsl"
)

type cliPS struct{ inbound string }

func (p *cliPS) Run(_ context.Context, s string) ([]byte, error) {
	if strings.Contains(s, "Get-NetFirewallHyperVVMSetting -PolicyStore") {
		return []byte(p.inbound), nil
	}
	p.inbound = s[strings.LastIndex(s, " ")+1:]
	return nil, nil
}

func TestWSLCommands(t *testing.T) {
	ps := &cliPS{inbound: "Allow"}
	old := psRunner
	psRunner = ps
	t.Cleanup(func() { psRunner = old })
	root := filepath.Join(t.TempDir(), "hobkeep")
	t.Setenv(home.EnvHome, root)

	out, _, err := runCLI(t, "wsl", "firewall", "block-inbound")
	if err != nil || !strings.Contains(out, `now blocked (was "Allow")`) || ps.inbound != "Block" {
		t.Fatalf("%s %v %s", out, err, ps.inbound)
	}
	m, err := manifest.Open(home.At(root).Manifest)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if !m.Has(manifest.KindFirewallRule, wsl.HyperVEntryID) {
		t.Error("not recorded")
	}
	if out, _, _ := runCLI(t, "wsl", "firewall"); !strings.Contains(out, "Block") {
		t.Errorf("status: %s", out)
	}

	conf := filepath.Join(t.TempDir(), "wsl.conf")
	if err := os.WriteFile(conf, wsl.Conf(), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, _, err := runCLI(t, "wsl", "check-conf", conf); err != nil || !strings.Contains(out, "locked down") {
		t.Errorf("good conf: %s %v", out, err)
	}
	if err := os.WriteFile(conf, []byte("[interop]\nenabled=true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, _, err := runCLI(t, "wsl", "check-conf", conf); err == nil || !strings.Contains(out, "interop.enabled is true") {
		t.Errorf("bad conf: %s %v", out, err)
	}
	if out, _, err := runCLI(t, "wsl", "fstab", `E:\models`, "/srv/models", "--uid", "5"); err != nil || !strings.Contains(out, "E:/models /srv/models drvfs") || !strings.Contains(out, "uid=5,") {
		t.Errorf("fstab: %s %v", out, err)
	}
}

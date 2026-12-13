package wsl

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hobkeep/hobkeep/internal/manifest"
)

func TestConfPassesItsOwnCheck(t *testing.T) {
	if bad := CheckConf(Conf()); len(bad) != 0 {
		t.Fatal(bad)
	}
}

func TestCheckConf(t *testing.T) {
	for name, tc := range map[string]struct {
		conf string
		bad  []string
	}{
		"empty":                        {"", []string{"automount.enabled is unset", "automount.mountFsTab is unset", "interop.appendWindowsPath is unset", "interop.enabled is unset"}},
		"case and quotes and comments": {"[Automount]\nEnabled = FALSE # off\nmountFsTab=\"true\"\n[interop]\nenabled=false ; no\nappendWindowsPath=False\n", nil},
		"interop on":                   {strings.Replace(string(Conf()), "[interop]\nenabled=false", "[interop]\nenabled=true", 1), []string{"interop.enabled is true"}},
		"setting in the wrong section": {"[boot]\nenabled=false\n[automount]\nmountFsTab=true\n[interop]\nenabled=false\nappendWindowsPath=false\n", []string{"automount.enabled is unset"}},
		"later value wins":             {string(Conf()) + "[automount]\nenabled=true\n", []string{"automount.enabled is true"}},
	} {
		got := CheckConf([]byte(tc.conf))
		if len(got) != len(tc.bad) {
			t.Errorf("%s: %q", name, got)
			continue
		}
		for i := range got {
			if !strings.HasPrefix(got[i], tc.bad[i]) {
				t.Errorf("%s: %q, want prefix %q", name, got[i], tc.bad[i])
			}
		}
	}
}

func TestFstabLine(t *testing.T) {
	got, err := FstabLine(`e:\AI Models\hobkeep`, "/var/lib/hobkeep/models", 999, 998)
	want := `E:/AI\040Models/hobkeep /var/lib/hobkeep/models drvfs metadata,uid=999,gid=998,umask=077,fmask=077,dmask=077,noexec,nosuid,nodev,nofail 0 0`
	if err != nil || got != want {
		t.Fatalf("%s %v\nwant %s", got, err, want)
	}
	if got, _ := FstabLine(`D:/x#y`, "/m", 1, 1); !strings.HasPrefix(got, `D:/x\043y /m `) {
		t.Errorf("hash: %s", got)
	}
	for _, bad := range [][2]string{
		{`E:\`, "/m"},              // a whole drive
		{`E:`, "/m"},               // not absolute
		{`\\server\share\x`, "/m"}, // UNC
		{`relative\x`, "/m"},
		{`E:\a\..\b`, "/m"},
		{`E:\a\\b`, "/m"},
		{"E:\\a\nE:/ /mnt/c drvfs", "/m"}, // a second fstab line
		{`E:\a`, "relative"},
		{`E:\a`, "/m/../etc"},
		{`E:\a`, "/m\n/x"},
	} {
		if l, err := FstabLine(bad[0], bad[1], 1, 1); err == nil {
			t.Errorf("%q %q accepted: %s", bad[0], bad[1], l)
		}
	}
	if _, err := FstabLine(`E:\a`, "/m", -1, 0); err == nil {
		t.Error("negative uid accepted")
	}
}

// fakePS records scripts and plays a Hyper-V firewall.
type fakePS struct {
	inbound string
	scripts []string
	fail    bool
}

func (f *fakePS) Run(_ context.Context, s string) ([]byte, error) {
	f.scripts = append(f.scripts, s)
	if strings.Contains(s, "Get-NetFirewallHyperVVMSetting -PolicyStore") {
		if f.inbound == "" {
			return []byte("unavailable\r\n"), nil
		}
		return []byte(f.inbound + "\r\n"), nil
	}
	if f.fail {
		return nil, errors.New("access denied")
	}
	for _, a := range []string{ActionNotConfigured, ActionAllow, ActionBlock} {
		if strings.HasSuffix(s, "-DefaultInboundAction "+a) {
			f.inbound = a
		}
	}
	return nil, nil
}

func openManifest(t *testing.T) *manifest.Manifest {
	t.Helper()
	m, err := manifest.Open(filepath.Join(t.TempDir(), "manifest.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	return m
}

func TestBlockInbound(t *testing.T) {
	ctx := context.Background()
	ps := &fakePS{inbound: ActionNotConfigured}
	m := openManifest(t)
	prev, err := BlockInbound(ctx, ps, m)
	if err != nil || prev != ActionNotConfigured || ps.inbound != ActionBlock {
		t.Fatalf("%s %v %s", prev, err, ps.inbound)
	}
	if !strings.Contains(ps.scripts[1], VMCreatorID) || !strings.Contains(ps.scripts[1], "PersistentStore") {
		t.Errorf("script %s", ps.scripts[1])
	}
	es := m.Entries()
	if len(es) != 1 || es[0].Kind != manifest.KindFirewallRule || es[0].ID != HyperVEntryID || es[0].Attrs[AttrPrevious] != ActionNotConfigured {
		t.Fatalf("manifest %+v", es)
	}
	// Already blocked: nothing to do.
	n := len(ps.scripts)
	if prev, err := BlockInbound(ctx, ps, m); err != nil || prev != ActionBlock || len(ps.scripts) != n+1 {
		t.Errorf("again: %s %v", prev, err)
	}
	// Someone turned it back on: block again, keep the first previous value.
	ps.inbound = ActionAllow
	if _, err := BlockInbound(ctx, ps, m); err != nil || ps.inbound != ActionBlock || len(m.Entries()) != 1 || m.Entries()[0].Attrs[AttrPrevious] != ActionNotConfigured {
		t.Errorf("re-block: %v %+v", err, m.Entries())
	}
	if err := RestoreInbound(ctx, ps, ActionNotConfigured); err != nil || ps.inbound != ActionNotConfigured {
		t.Errorf("restore: %v %s", err, ps.inbound)
	}
}

func TestBlockInboundFailures(t *testing.T) {
	ctx := context.Background()
	if _, err := BlockInbound(ctx, &fakePS{}, openManifest(t)); !errors.Is(err, ErrNoHyperVFirewall) {
		t.Errorf("unavailable: %v", err)
	}
	m := openManifest(t)
	if _, err := BlockInbound(ctx, &fakePS{inbound: ActionAllow, fail: true}, m); err == nil || !strings.Contains(err.Error(), "administrator") {
		t.Errorf("not admin: %v", err)
	}
	if _, err := InboundAction(ctx, &fakePS{inbound: "Block; Remove-Item C:\\"}); err == nil {
		t.Error("odd output accepted")
	}
	ps := &fakePS{inbound: ActionBlock}
	for _, bad := range []string{"", "Allow; calc.exe", "block", "NotConfigured\n"} {
		if err := RestoreInbound(ctx, ps, bad); err == nil {
			t.Errorf("restore %q accepted", bad)
		}
	}
	if len(ps.scripts) != 0 {
		t.Errorf("a script ran for an invalid value: %q", ps.scripts)
	}
}

// hungWSL never answers, as wsl.exe does now and then.
type hungWSL struct{}

func (hungWSL) Run(ctx context.Context, _ ...string) ([]byte, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestHungWSL(t *testing.T) {
	oldP, oldS := probeLimit, stopLimit
	probeLimit, stopLimit = 10*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() { probeLimit, stopLimit = oldP, oldS })
	if s := BootState(context.Background(), hungWSL{}); !strings.Contains(s, "dmesg") {
		t.Errorf("boot state: %s", s)
	}
	if err := Stop(context.Background(), hungWSL{}); err == nil || !strings.Contains(err.Error(), "wsl --shutdown") {
		t.Errorf("stop: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := Stop(ctx, hungWSL{}); !errors.Is(err, context.Canceled) {
		t.Errorf("stop, cancelled by the user: %v", err)
	}
}

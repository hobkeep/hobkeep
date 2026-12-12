package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net"
	"net/http"
	"net/http/httptest"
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

type cliWSL struct {
	distros  []string
	imported string
}

func (w *cliWSL) Run(_ context.Context, args ...string) ([]byte, error) {
	switch args[0] {
	case "--list":
		return []byte(strings.Join(w.distros, "\n")), nil
	case "--import":
		b, err := os.ReadFile(args[3])
		if err != nil {
			return nil, err
		}
		w.imported = string(b)
		w.distros = append(w.distros, args[1])
	}
	return nil, nil
}

func TestWSLInstall(t *testing.T) {
	image := filepath.Join(t.TempDir(), "hobkeep-wsl-rootfs-amd64.tar.gz")
	data := []byte("a tiny stand-in for the image")
	if err := os.WriteFile(image, data, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	pin := wsl.RootfsPin{Arch: "amd64", Snapshot: "20261201T000000Z", File: "hobkeep-wsl-rootfs-amd64.tar.gz", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data))}

	w, ps := &cliWSL{}, &cliPS{inbound: "Allow"}
	oldW, oldPS, oldOS, oldPin := wslRunner, psRunner, hostOS, rootfsPin
	wslRunner, psRunner, hostOS = w, ps, "windows"
	rootfsPin = func(string) (wsl.RootfsPin, error) { return pin, nil }
	t.Cleanup(func() { wslRunner, psRunner, hostOS, rootfsPin = oldW, oldPS, oldOS, oldPin })
	root := filepath.Join(t.TempDir(), "hobkeep")
	t.Setenv(home.EnvHome, root)

	out, _, err := runCLI(t, "wsl", "install", "--image", image)
	if err != nil || !strings.Contains(out, "Imported the hobkeep WSL distro") || !strings.Contains(out, "now blocked") {
		t.Fatalf("%s %v", out, err)
	}
	if w.imported != string(data) || ps.inbound != "Block" {
		t.Fatalf("imported %q, inbound %s", w.imported, ps.inbound)
	}
	if _, err := os.Stat(filepath.Join(root, "wsl", pin.File)); !os.IsNotExist(err) {
		t.Error("the staged image copy was left behind")
	}
	m, err := manifest.Open(home.At(root).Manifest)
	if err != nil {
		t.Fatal(err)
	}
	if !m.Has(manifest.KindWSLDistro, wsl.DistroName) || !m.Has(manifest.KindFirewallRule, wsl.HyperVEntryID) {
		t.Error("not recorded")
	}
	_ = m.Close()

	if out, _, err := runCLI(t, "wsl", "install", "--image", image); err != nil || !strings.Contains(out, "already installed") {
		t.Fatalf("second run: %s %v", out, err)
	}

	// A tampered image is refused and nothing is imported.
	w2 := &cliWSL{}
	wslRunner = w2
	t.Setenv(home.EnvHome, filepath.Join(t.TempDir(), "hobkeep2"))
	if err := os.WriteFile(image, []byte("a tiny stand-in for the imagE"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runCLI(t, "wsl", "install", "--image", image); err == nil || !strings.Contains(err.Error(), "does not match the pin") {
		t.Fatalf("tampered image: %v", err)
	}
	if len(w2.distros) != 0 {
		t.Fatal("a tampered image was imported")
	}

	hostOS = "linux"
	if _, _, err := runCLI(t, "wsl", "install", "--image", image); err == nil {
		t.Fatal("install ran off Windows")
	}
}

func TestWSLInstallDownloadsTheReleaseImage(t *testing.T) {
	data := []byte("the release image stand-in")
	sum := sha256.Sum256(data)
	pin := wsl.RootfsPin{Arch: "amd64", Snapshot: "20261201T000000Z", File: "hobkeep-wsl-rootfs-amd64.tar.gz", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data))}
	var paths []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Host+r.URL.Path)
		if r.Host == "github.com" {
			http.Redirect(w, r, "https://release-assets.githubusercontent.com/asset", http.StatusFound)
			return
		}
		_, _ = w.Write(data)
	}))
	t.Cleanup(srv.Close)
	c := srv.Client()
	tr := c.Transport.(*http.Transport).Clone()
	addr := srv.Listener.Addr().String()
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
	// The test certificate names example.com; check it against that
	// whichever host is asked for (the test server's roots are kept).
	tr.TLSClientConfig.ServerName = "example.com"
	c.Transport = tr

	w, ps := &cliWSL{}, &cliPS{inbound: "Block"}
	oldW, oldPS, oldOS, oldPin, oldC, oldV := wslRunner, psRunner, hostOS, rootfsPin, releaseClient, releaseVersion
	wslRunner, psRunner, hostOS, releaseClient = w, ps, "windows", c
	rootfsPin = func(string) (wsl.RootfsPin, error) { return pin, nil }
	t.Cleanup(func() {
		wslRunner, psRunner, hostOS, rootfsPin, releaseClient, releaseVersion = oldW, oldPS, oldOS, oldPin, oldC, oldV
	})
	t.Setenv(home.EnvHome, filepath.Join(t.TempDir(), "hobkeep"))

	releaseVersion = func() string { return "dev" }
	if _, _, err := runCLI(t, "wsl", "install"); err == nil || !strings.Contains(err.Error(), "not a release build") {
		t.Fatalf("dev build: %v", err)
	}

	releaseVersion = func() string { return "v0.1.0" }
	out, _, err := runCLI(t, "wsl", "install")
	if err != nil || w.imported != string(data) {
		t.Fatalf("%s %v", out, err)
	}
	want := "github.com/hobkeep/hobkeep/releases/download/v0.1.0/" + pin.File
	if len(paths) != 2 || paths[0] != want {
		t.Fatalf("requests %v", paths)
	}

	// A release asset that does not match the pin is refused.
	w2 := &cliWSL{}
	wslRunner = w2
	t.Setenv(home.EnvHome, filepath.Join(t.TempDir(), "hobkeep2"))
	data = []byte("the release image stand-iN")
	if _, _, err := runCLI(t, "wsl", "install"); err == nil || len(w2.distros) != 0 {
		t.Fatalf("tampered download: %v, imported %v", err, w2.distros)
	}
}

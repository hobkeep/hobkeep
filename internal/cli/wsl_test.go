package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hobkeep/hobkeep/internal/home"
	"github.com/hobkeep/hobkeep/internal/install"
	"github.com/hobkeep/hobkeep/internal/manifest"
	"github.com/hobkeep/hobkeep/internal/storage"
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
	// The distro: whether the service is installed and with which binary,
	// and what ran through a Session.
	staged, service []byte
	attached        [][]string
	background      [][]string
	terminated      bool
	corrupt         bool // the copy into the distro goes wrong
	wedged          bool // a restart does not help either
	engineDown      bool // the service was installed but its engine is not running
	hobkeep         func(args []string, out io.Writer) error
	fstab           string
	mounted         bool
	noMount         bool // mounting the models folder fails
}

// Attach plays the distro for wsl.Session.
func (w *cliWSL) Attach(_ context.Context, in io.Reader, out, _ io.Writer, args ...string) error {
	w.attached = append(w.attached, args)
	prog := args[7:] // after --distribution hobkeep --user U --cd / --exec
	switch prog[0] {
	case "/usr/bin/dd":
		b, err := io.ReadAll(in)
		if prog[1] == "of=/etc/fstab" {
			w.fstab = string(b)
			return err
		}
		if w.corrupt {
			b = append(b, 'x')
		}
		w.staged = b
		return err
	case "/root/hobkeep":
		w.service = w.staged
		w.engineDown = false
	case "/usr/local/lib/hobkeep/hobkeep":
		if w.hobkeep != nil {
			return w.hobkeep(prog[1:], out)
		}
	}
	return nil
}

func (w *cliWSL) Background(args ...string) error {
	w.background = append(w.background, args)
	return nil
}

func (w *cliWSL) inside(prog []string) ([]byte, error) {
	if prog[0] == "/usr/bin/test" && prog[1] == "-S" && w.engineDown {
		return nil, errors.New("exit status 1")
	}
	switch prog[0] {
	case "/usr/bin/id":
		return []byte("995\n"), nil
	case "/usr/bin/mountpoint":
		if !w.mounted {
			return nil, errors.New("exit status 32")
		}
	}
	if prog[0] == "/usr/bin/sha256sum" {
		b := w.service
		if prog[1] == "/root/hobkeep" {
			b = w.staged
		}
		if b == nil {
			return []byte("No such file or directory"), errors.New("exit status 1")
		}
		return []byte(fmt.Sprintf("%x  %s\n", sha256.Sum256(b), prog[1])), nil
	}
	return nil, nil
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
	case "--distribution":
		return w.inside(args[7:])
	case "--terminate":
		w.terminated = true
		w.mounted = strings.Contains(w.fstab, " drvfs ") && !w.noMount
		w.engineDown = w.wedged
	}
	return nil, nil
}

// useSession makes w the distro's Session for the test and returns a
// stand-in Linux binary.
func useSession(t *testing.T, w *cliWSL) string {
	t.Helper()
	old := wslSession
	wslSession = w
	t.Cleanup(func() { wslSession = old })
	bin := filepath.Join(t.TempDir(), "hobkeep-linux")
	if err := os.WriteFile(bin, []byte("a linux hobkeep"), 0o600); err != nil {
		t.Fatal(err)
	}
	return bin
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

	bin := useSession(t, w)
	out, _, err := runCLI(t, "wsl", "install", "--image", image, "--linux-binary", bin)
	if err != nil || !strings.Contains(out, "Imported the hobkeep WSL distro") || !strings.Contains(out, "now blocked") {
		t.Fatalf("%s %v", out, err)
	}
	if string(w.service) != "a linux hobkeep" {
		t.Fatalf("service binary %q", w.service)
	}
	if fs, _ := filepath.Glob(filepath.Join(root, "wsl", "hobkeep-linux-*")); len(fs) != 0 {
		t.Error("the staged Linux binary was left behind")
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

	if out, _, err := runCLI(t, "wsl", "install", "--linux-binary", bin); err != nil || !strings.Contains(out, "already installed") || !strings.Contains(out, "up to date") {
		t.Fatalf("second run: %s %v", out, err)
	}

	// Another binary updates the service; one that arrives changed does not.
	if err := os.WriteFile(bin, []byte("a newer hobkeep"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.corrupt = true
	if _, _, err := runCLI(t, "wsl", "install", "--linux-binary", bin); err == nil || string(w.service) != "a linux hobkeep" {
		t.Fatalf("a changed copy was installed: %v %q", err, w.service)
	}
	w.corrupt = false
	if out, _, err := runCLI(t, "wsl", "install", "--linux-binary", bin); err != nil || string(w.service) != "a newer hobkeep" {
		t.Fatalf("update: %s %v", out, err)
	}
	// The binary is there but the engine is not: install finishes the job.
	w.engineDown = true
	oldWait := serviceWait
	serviceWait = time.Millisecond
	out, _, err = runCLI(t, "wsl", "install", "--linux-binary", bin)
	serviceWait = oldWait
	if err != nil || w.engineDown || strings.Contains(out, "up to date") {
		t.Fatalf("repair: %s %v", out, err)
	}
	// A release build refuses any other file.
	oldLinux := linuxBinaryPin
	linuxBinaryPin = func(string) (wsl.BinaryPin, bool, error) {
		return wsl.BinaryPin{File: "hobkeep-linux-amd64", SHA256: strings.Repeat("0", 64), Size: 15}, true, nil
	}
	_, _, err = runCLI(t, "wsl", "install", "--linux-binary", bin)
	linuxBinaryPin = oldLinux
	if err == nil || !strings.Contains(err.Error(), "does not match the pin") {
		t.Fatalf("unpinned binary: %v", err)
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

	// The same bytes stand in for the Linux binary.
	useSession(t, w)
	oldLinux := linuxBinaryPin
	linuxBinaryPin = func(string) (wsl.BinaryPin, bool, error) {
		return wsl.BinaryPin{File: "hobkeep-linux-amd64", SHA256: pin.SHA256, Size: pin.Size}, true, nil
	}
	t.Cleanup(func() { linuxBinaryPin = oldLinux })

	releaseVersion = func() string { return "v0.1.0" }
	out, _, err := runCLI(t, "wsl", "install")
	if err != nil || w.imported != string(data) {
		t.Fatalf("%s %v", out, err)
	}
	want := "github.com/hobkeep/hobkeep/releases/download/v0.1.0/" + pin.File
	if len(paths) != 4 || paths[0] != want || !strings.HasSuffix(paths[2], "/v0.1.0/hobkeep-linux-amd64") || string(w.service) != string(data) {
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

func TestWindowsForwardsToTheDistro(t *testing.T) {
	w := &cliWSL{}
	oldW, oldPS, oldOS, oldArgs := wslRunner, psRunner, hostOS, osArgs
	wslRunner, psRunner, hostOS = w, &cliPS{inbound: "Block"}, "windows"
	t.Cleanup(func() { wslRunner, psRunner, hostOS, osArgs = oldW, oldPS, oldOS, oldArgs })
	useSession(t, w)
	root := filepath.Join(t.TempDir(), "hobkeep")
	t.Setenv(home.EnvHome, root)
	run := func(args ...string) (string, error) {
		osArgs = func() []string { return args }
		out, _, err := runCLI(t, args...)
		return out, err
	}

	if _, err := run("up"); err == nil || !strings.Contains(err.Error(), "hobkeep wsl install") {
		t.Fatalf("no distro: %v", err)
	}
	_, man, err := install.PrepareHome(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := man.Record(manifest.KindWSLDistro, wsl.DistroName, nil, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	_ = man.Close()
	w.distros = []string{wsl.DistroName}

	// A typo fails here, without touching the distro.
	if _, err := run("up", "--prot", "1"); err == nil || len(w.background)+len(w.attached) != 0 {
		t.Fatalf("bad flag: %v %v", err, w.attached)
	}
	w.hobkeep = func(args []string, out io.Writer) error {
		fmt.Fprintln(out, "inside:", strings.Join(args, " "))
		return nil
	}
	if out, err := run("up", "--port", "7001"); err != nil || out != "inside: up --port 7001\n" || len(w.background) != 1 {
		t.Fatalf("up: %q %v %v", out, err, w.background)
	}
	if got := strings.Join(w.attached[0][:7], " "); got != "--distribution hobkeep --user hobkeep-cli --cd / --exec" {
		t.Errorf("runs as: %s", got)
	}
	if out, err := run("models", "pull", "x"); err != nil || out != "inside: models pull x\n" || w.terminated {
		t.Fatalf("pull: %q %v", out, err)
	}
	oldVol := windowsVolume
	windowsVolume = func(string) (storage.Volume, error) {
		return storage.Volume{Total: 100 << 30, Free: 1 << 30}, nil
	}
	n := len(w.attached)
	_, err = run("models", "pull", "stories15m-q4_0")
	if out, err := run("models", "choose", "--custom"); err != nil || out != "inside: models choose --custom --host-drive=107374182400:1073741824\n" {
		t.Errorf("choose: %q %v", out, err)
	}
	windowsVolume = oldVol
	if err == nil || !strings.Contains(err.Error(), "Windows drive") || len(w.attached) != n+1 {
		t.Fatalf("pull on a full Windows drive: %v", err)
	}
	if _, err := run("down"); err != nil || !w.terminated {
		t.Fatalf("down: %v, terminated %v", err, w.terminated)
	}

	// A distro that boots wedged is restarted, once.
	oldWait := readyWait
	readyWait = time.Millisecond
	t.Cleanup(func() { readyWait = oldWait })
	w.engineDown, w.terminated, w.background = true, false, nil
	if out, err := run("up"); err != nil || out != "inside: up\n" || !w.terminated || len(w.background) != 2 {
		t.Fatalf("wedged boot: %q %v, terminated %v, %d keepalives", out, err, w.terminated, len(w.background))
	}
	w.engineDown, w.wedged, w.background = true, true, nil
	if _, err := run("up"); err == nil || len(w.background) != 2 {
		t.Fatalf("still wedged: %v, %d keepalives", err, len(w.background))
	}
	// Other commands never restart it.
	w.terminated = false
	if _, err := run("status"); err == nil || w.terminated {
		t.Fatalf("status on a wedged distro: %v, terminated %v", err, w.terminated)
	}
	w.engineDown, w.wedged = false, false

	w.hobkeep = func(_ []string, out io.Writer) error {
		fmt.Fprint(out, `{"results":[{"id":"ports","title":"Ports","status":"fail","detail":"0.0.0.0"}]}`)
		return errors.New("exit status 1")
	}
	out, err := run("doctor", "--json", "--skip-egress")
	if err == nil || !strings.Contains(out, `"distro-ports"`) || !strings.Contains(out, "0.0.0.0") || strings.Contains(out, `"docker"`) {
		t.Fatalf("doctor: %v %s", err, out)
	}
}

// Every command named for forwarding exists, so a rename cannot quietly
// leave one running on the wrong side.
func TestForwardedCommandsExist(t *testing.T) {
	root := NewRootCmd(testInfo)
	for name := range inDistro {
		c, rest, err := root.Find(strings.Fields(name)[1:])
		if err != nil || len(rest) != 0 || c.CommandPath() != name || c.RunE == nil {
			t.Errorf("%s: %v %v", name, rest, err)
		}
	}
}

// A macOS release downloads the Linux binary its pin names into the private
// folder, uses a matching copy as it is, and refuses one that does not match.
func TestReleaseLinuxBinary(t *testing.T) {
	data := []byte("the linux hobkeep stand-in")
	sum := sha256.Sum256(data)
	pin := wsl.BinaryPin{File: "hobkeep-linux-arm64", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data))}
	gets := 0
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host == "github.com" {
			http.Redirect(w, r, "https://release-assets.githubusercontent.com/asset", http.StatusFound)
			return
		}
		gets++
		_, _ = w.Write(data)
	}))
	t.Cleanup(srv.Close)
	c := srv.Client()
	tr := c.Transport.(*http.Transport).Clone()
	addr := srv.Listener.Addr().String()
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
	tr.TLSClientConfig.ServerName = "example.com"
	c.Transport = tr
	oldC, oldV, oldLinux := releaseClient, releaseVersion, linuxBinaryPin
	releaseClient = c
	t.Cleanup(func() { releaseClient, releaseVersion, linuxBinaryPin = oldC, oldV, oldLinux })

	l, m, err := install.PrepareHome(filepath.Join(t.TempDir(), "hobkeep"))
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	ctx := context.Background()

	linuxBinaryPin = func(string) (wsl.BinaryPin, bool, error) { return wsl.BinaryPin{}, false, nil }
	if _, err := releaseLinuxBinary(ctx, io.Discard, l, m); err == nil || !strings.Contains(err.Error(), "--linux-binary") {
		t.Fatalf("dev build: %v", err)
	}
	linuxBinaryPin = func(string) (wsl.BinaryPin, bool, error) { return pin, true, nil }
	releaseVersion = func() string { return "v0.1.0" }
	p, err := releaseLinuxBinary(ctx, io.Discard, l, m)
	if err != nil || filepath.Dir(p) != filepath.Join(l.State, "linux") {
		t.Fatalf("%s %v", p, err)
	}
	if b, _ := os.ReadFile(p); string(b) != string(data) || gets != 1 {
		t.Fatalf("file %q after %d downloads", b, gets)
	}
	if _, err := releaseLinuxBinary(ctx, io.Discard, l, m); err != nil || gets != 1 {
		t.Fatalf("a matching copy was downloaded again: %v, %d", err, gets)
	}
	// A copy that changed is replaced; a download that does not match is refused.
	_ = os.WriteFile(p, []byte("swapped"), 0o600)
	data = []byte("the linux hobkeep stand-iN")
	if _, err := releaseLinuxBinary(ctx, io.Discard, l, m); err == nil {
		t.Fatal("a download that does not match the pin was used")
	}
}

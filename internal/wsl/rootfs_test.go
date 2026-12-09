package wsl

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPinnedRootfsIsValid(t *testing.T) {
	p, err := Rootfs("amd64")
	if err != nil {
		t.Fatal(err)
	}
	if p.Arch != "amd64" {
		t.Fatalf("arch %q", p.Arch)
	}
	if _, err := Rootfs("riscv64"); !errors.Is(err, ErrNoRootfs) {
		t.Fatalf("riscv64: %v", err)
	}
}

// The image's /etc/wsl.conf is the file in distro/wsl, which must be what
// the engine writes and checks.
func TestImageWSLConfMatchesEngine(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "distro", "wsl", "wsl.conf"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b, Conf()) {
		t.Fatal("distro/wsl/wsl.conf differs from wsl.Conf(); regenerate it with: hobkeep wsl conf > distro/wsl/wsl.conf")
	}
	if bad := CheckConf(b); len(bad) > 0 {
		t.Fatal(bad)
	}
}

func pinFor(t *testing.T, data []byte) (string, RootfsPin) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "hobkeep-wsl-rootfs-amd64.tar.gz")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return path, RootfsPin{
		Arch: "amd64", Snapshot: "20261201T000000Z", File: "hobkeep-wsl-rootfs-amd64.tar.gz",
		SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data)),
	}
}

func TestVerifyRootfs(t *testing.T) {
	path, p := pinFor(t, []byte("not really a tarball"))
	if err := VerifyRootfs(path, p); err != nil {
		t.Fatal(err)
	}

	wrongHash := p
	wrongHash.SHA256 = strings.Repeat("0", 64)
	if err := VerifyRootfs(path, wrongHash); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("wrong hash: %v", err)
	}

	wrongSize := p
	wrongSize.Size++
	if err := VerifyRootfs(path, wrongSize); err == nil || !strings.Contains(err.Error(), "bytes") {
		t.Fatalf("wrong size: %v", err)
	}

	if err := VerifyRootfs(filepath.Dir(path), p); err == nil {
		t.Fatal("a directory was accepted")
	}
}

func TestRootfsPinValidate(t *testing.T) {
	_, good := pinFor(t, []byte("x"))
	for name, mut := range map[string]func(*RootfsPin){
		"arch":     func(p *RootfsPin) { p.Arch = "i386" },
		"snapshot": func(p *RootfsPin) { p.Snapshot = "latest" },
		"file":     func(p *RootfsPin) { p.File = "../evil.tar.gz" },
		"hash":     func(p *RootfsPin) { p.SHA256 = strings.Repeat("A", 64) },
		"size":     func(p *RootfsPin) { p.Size = 0 },
	} {
		p := good
		mut(&p)
		if err := p.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestImportArgs(t *testing.T) {
	got, err := ImportArgs(`C:\Users\u\AppData\Local\hobkeep\wsl`, `C:\Users\u\AppData\Local\hobkeep\hobkeep-wsl-rootfs-amd64.tar.gz`)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"--import", "hobkeep", `C:\Users\u\AppData\Local\hobkeep\wsl`, `C:\Users\u\AppData\Local\hobkeep\hobkeep-wsl-rootfs-amd64.tar.gz`, "--version", "2"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got %q", got)
	}
	if _, err := ImportArgs("relative", `C:\x.tar.gz`); err == nil {
		t.Fatal("relative install dir accepted")
	}
}

// The pin must name the snapshot the build script uses, so bumping one
// without the other fails here rather than in the rootfs CI job.
func TestPinSnapshotMatchesBuildScript(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "distro", "wsl", "mkrootfs.sh"))
	if err != nil {
		t.Fatal(err)
	}
	var snap string
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "snapshot="); ok {
			snap = v
		}
	}
	for _, arch := range []string{"amd64", "arm64"} {
		p, err := Rootfs(arch)
		if err != nil {
			t.Fatal(err)
		}
		if p.Snapshot != snap {
			t.Errorf("%s pin snapshot %s, build script %s", arch, p.Snapshot, snap)
		}
	}
}

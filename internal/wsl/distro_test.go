package wsl

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/hobkeep/hobkeep/internal/manifest"
)

func utf16le(s string) []byte {
	var b []byte
	for _, u := range utf16.Encode([]rune(s)) {
		b = append(b, byte(u), byte(u>>8))
	}
	return b
}

type fakeWSL struct {
	distros    []string
	calls      [][]string
	failImport bool
}

func (f *fakeWSL) Run(_ context.Context, args ...string) ([]byte, error) {
	f.calls = append(f.calls, args)
	switch args[0] {
	case "--list":
		if len(f.distros) == 0 {
			return utf16le("Windows Subsystem for Linux has no installed distributions.\r\n"), errors.New("exit status 1")
		}
		return utf16le(strings.Join(f.distros, "\r\n") + "\r\n"), nil
	case "--import":
		if f.failImport {
			return utf16le("The operation could not be started.\r\n"), errors.New("exit status 1")
		}
		f.distros = append(f.distros, args[1])
	case "--unregister":
		for i, d := range f.distros {
			if d == args[1] {
				f.distros = append(f.distros[:i], f.distros[i+1:]...)
				return nil, nil
			}
		}
		return utf16le("There is no distribution with the supplied name.\r\n"), errors.New("exit status 1")
	}
	return nil, nil
}

func TestImport(t *testing.T) {
	path, pin := pinFor(t, []byte("rootfs"))
	dir := filepath.Join(t.TempDir(), "wsl")
	w := &fakeWSL{distros: []string{"Ubuntu"}}
	man := openManifest(t)

	if err := Import(context.Background(), w, man, dir, path, pin); err != nil {
		t.Fatal(err)
	}
	if ok, _ := Installed(context.Background(), w); !ok {
		t.Fatal("not installed after import")
	}
	es := man.Entries()
	if len(es) != 1 || es[0].Kind != manifest.KindWSLDistro || es[0].State != manifest.StateDone || es[0].Attrs[AttrInstallDir] != dir {
		t.Fatalf("manifest: %+v", es)
	}
	if err := Import(context.Background(), w, man, dir, path, pin); !errors.Is(err, ErrDistroExists) {
		t.Fatalf("second import: %v", err)
	}
	if err := Unregister(context.Background(), w); err != nil {
		t.Fatal(err)
	}
	if err := Unregister(context.Background(), w); err == nil {
		t.Fatal("unregistering a missing distro succeeded")
	}
}

func TestImportRefusesUnpinnedImage(t *testing.T) {
	path, pin := pinFor(t, []byte("rootfs"))
	pin.SHA256 = strings.Repeat("1", 64)
	w := &fakeWSL{}
	man := openManifest(t)
	if err := Import(context.Background(), w, man, `C:\hk\wsl`, path, pin); err == nil {
		t.Fatal("imported an image that does not match the pin")
	}
	if len(man.Entries()) != 0 || len(w.calls) != 0 {
		t.Fatal("something was recorded or run for a refused image")
	}
}

func TestInterruptedImportStaysPending(t *testing.T) {
	path, pin := pinFor(t, []byte("rootfs"))
	w := &fakeWSL{failImport: true}
	man := openManifest(t)
	if err := Import(context.Background(), w, man, `C:\hk\wsl`, path, pin); err == nil || !strings.Contains(err.Error(), "could not be started") {
		t.Fatalf("failed import: %v", err)
	}
	if es := man.Entries(); len(es) != 1 || es[0].State != manifest.StatePending {
		t.Fatalf("a failed import must stay pending for uninstall: %+v", es)
	}
}

func TestDecodeWSL(t *testing.T) {
	if got := decodeWSL(append([]byte{0xff, 0xfe}, utf16le("hobkeep\r\n")...)); strings.TrimSpace(got) != "hobkeep" {
		t.Fatalf("%q", got)
	}
	if got := decodeWSL([]byte("plain")); got != "plain" {
		t.Fatalf("%q", got)
	}
}

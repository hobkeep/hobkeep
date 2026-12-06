package install

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/hobkeep/hobkeep/internal/manifest"
)

func TestPrepareHomeIsIdempotent(t *testing.T) {
	root := filepath.Join(t.TempDir(), "hobkeep")
	l, m, err := PrepareHome(root)
	if err != nil {
		t.Fatal(err)
	}
	n := len(m.Entries())
	_ = m.Close()
	if n != 1+len(l.Subdirs()) {
		t.Fatalf("entries = %d", n)
	}
	l2, m2, err := PrepareHome(root)
	if err != nil {
		t.Fatal(err)
	}
	defer m2.Close()
	if len(m2.Entries()) != n || l2.InstallID != l.InstallID {
		t.Fatalf("second run changed the manifest or install ID")
	}
	if m2.Entries()[0].Kind != manifest.KindHome {
		t.Fatal("home must be the first entry so it is reversed last")
	}
	if runtime.GOOS != "windows" {
		for _, d := range append(l.Subdirs(), root) {
			fi, err := os.Stat(d)
			if err != nil || fi.Mode().Perm() != 0o700 {
				t.Errorf("%s: %v %v", d, fi.Mode().Perm(), err)
			}
		}
	}
}

func TestPrepareHomeRefusesForeignDirectory(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "notes.txt"), []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		_ = os.Chmod(root, 0o700)
	}
	if _, _, err := PrepareHome(root); err == nil {
		t.Fatal("must not adopt a non-empty directory it did not create")
	}
}

func TestPrepareHomeRefusesSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	dir := t.TempDir()
	link := filepath.Join(dir, "hobkeep")
	if err := os.Symlink(t.TempDir(), link); err != nil {
		t.Fatal(err)
	}
	if _, _, err := PrepareHome(link); err == nil {
		t.Fatal("must refuse a symlinked hobkeep directory")
	}
}

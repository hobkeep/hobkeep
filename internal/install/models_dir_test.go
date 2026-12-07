package install

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/hobkeep/hobkeep/internal/storage"
)

func TestPrepareHomeUsesModelsDir(t *testing.T) {
	base := t.TempDir()
	if r, err := filepath.EvalSymlinks(base); err == nil {
		base = r
	}
	root := filepath.Join(base, "hobkeep")
	l, m, err := PrepareHome(root)
	if err != nil {
		t.Fatal(err)
	}
	_ = m.Close()
	def := l.Models
	drive := filepath.Join(base, "drive")
	if err := os.Mkdir(drive, 0o700); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(drive, "models")
	if got, err := SetModelsDir(root, dir); err != nil || got != dir {
		t.Fatalf("set %s %v", got, err)
	}
	l, m, err = PrepareHome(root)
	if err != nil || l.Models != dir {
		t.Fatalf("layout models %s %v", l.Models, err)
	}
	_ = m.Close()

	// Drive unplugged: PrepareHome refuses, and the folder can still be
	// set back.
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if _, m, err := PrepareHome(root); !errors.Is(err, storage.ErrModelsDir) {
		t.Fatalf("missing drive: %v", err)
	} else if m != nil {
		_ = m.Close()
	}
	if got, err := SetModelsDir(root, def); err != nil || got != def {
		t.Fatalf("reset %s %v", got, err)
	}
	if l, m, err = PrepareHome(root); err != nil || l.Models != def {
		t.Fatalf("after reset %s %v", l.Models, err)
	}
	_ = m.Close()
}

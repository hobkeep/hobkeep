package stack

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hobkeep/hobkeep/internal/gguf/gguftest"
)

func TestCheckModels(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "models")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dir, "good.gguf"), gguftest.File(nil, 8), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "bad.gguf"), []byte("GGUF\x03\x00\x00\x00"), 0o600)
	found, err := ScanModels(dir)
	if err != nil || len(found) != 2 {
		t.Fatalf("%v %v", found, err)
	}
	var out bytes.Buffer
	ok, err := checkModels(&out, root, dir, found)
	if err != nil {
		t.Fatal(err)
	}
	if len(ok) != 1 || ok[0].File != "good.gguf" {
		t.Fatalf("kept %v", ok)
	}
	if s := out.String(); !strings.Contains(s, "refusing to load bad.gguf") || !strings.Contains(s, "good.gguf was not installed from the catalog") {
		t.Fatalf("out: %s", s)
	}
}

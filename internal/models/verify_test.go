package models

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestVerify(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "models")
	state := filepath.Join(root, "state", "models")
	for _, d := range []string{dir, state} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write := func(name, data string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	rec := Record{Model: "m"}
	for _, n := range []string{"good.gguf", "same-size.gguf", "longer.gguf", "gone.gguf", "folder.gguf"} {
		sum := sha256.Sum256([]byte("original"))
		rec.Files = append(rec.Files, RecordFile{Name: n, SHA256: hex.EncodeToString(sum[:]), Size: 8})
	}
	b, _ := json.Marshal(rec)
	if err := os.WriteFile(filepath.Join(state, "m.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	write("good.gguf", "original")
	write("same-size.gguf", "0riginal")
	write("longer.gguf", "original and more")
	write("by-hand.gguf", "x")
	write("notes.txt", "not a model")
	if err := os.Mkdir(filepath.Join(dir, "folder.gguf"), 0o700); err != nil {
		t.Fatal(err)
	}

	files, err := Verify(context.Background(), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]VerifyStatus{
		"good.gguf": VerifyOK, "same-size.gguf": VerifyChanged, "longer.gguf": VerifyChanged,
		"gone.gguf": VerifyMissing, "folder.gguf": VerifyChanged, "by-hand.gguf": VerifyUnknown,
	}
	if len(files) != len(want) {
		t.Errorf("%d files: %+v", len(files), files)
	}
	for _, f := range files {
		if f.Status != want[f.Name] {
			t.Errorf("%s: %s (%s), want %s", f.Name, f.Status, f.Detail, want[f.Name])
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Verify(ctx, root, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
}

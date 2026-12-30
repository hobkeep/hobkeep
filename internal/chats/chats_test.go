package chats

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const (
	id1 = "00000000000000000000000000000001"
	id2 = "00000000000000000000000000000002"
)

func TestSaveListDelete(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "hobkeep-chats")
	s := At(dir)
	if l, err := s.List(); err != nil || l == nil || len(l) != 0 {
		t.Fatalf("no folder yet: %v %v", l, err)
	}
	c := Chat{Title: "one", Model: "m", Messages: []Message{{Role: "user", Content: "hi"}, {Role: "assistant", Content: "yes", Thinking: "hm", Model: "m"}}}
	for _, id := range []string{id1, id2, id1} {
		if err := s.Put(id, c); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(dir, id1+".json"), old, old); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Get(id1); err != nil || len(got.Messages) != 2 || got.Messages[1] != c.Messages[1] {
		t.Fatalf("%+v %v", got, err)
	}
	if runtime.GOOS != "windows" {
		for p, want := range map[string]fs.FileMode{dir: 0o700, filepath.Join(dir, id1+".json"): 0o600} {
			if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != want {
				t.Errorf("%s: %v %v", p, fi.Mode(), err)
			}
		}
	}
	for name, text := range map[string]string{id1 + ".json": "{bad", "notes.txt": "mine", "new-1.tmp": "cut short"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	l, err := s.List()
	if err != nil || len(l) != 2 {
		t.Fatalf("%+v %v", l, err)
	}
	for _, e := range l {
		if e.ID == id1 && e.Title != "Damaged chat" || e.ID == id2 && (e.Title != "one" || e.Model != "m") {
			t.Errorf("%+v", e)
		}
	}
	if err := s.Delete(id1); err != nil {
		t.Fatal(err)
	}
	if err := s.Remove(); err == nil {
		t.Error("removed a folder with someone's own file in it")
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 || ents[0].Name() != "notes.txt" {
		t.Errorf("left: %v", ents)
	}
}

func TestIDsStayInTheFolder(t *testing.T) {
	s := At(t.TempDir())
	for _, id := range []string{"", "x", "../" + id1, id1 + "/", strings.ToUpper("abcdef") + id1[6:], id1 + "\n", id1 + "0"} {
		if _, err := s.Get(id); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Get(%q): %v", id, err)
		}
		if err := s.Put(id, Chat{}); err == nil {
			t.Errorf("Put(%q) worked", id)
		}
		if err := s.Delete(id); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Delete(%q): %v", id, err)
		}
	}
}

func TestSharedFolderIsRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no permission bits")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil { // #nosec G302 -- the point of the test
		t.Fatal(err)
	}
	if err := At(dir).Put(id1, Chat{}); err == nil {
		t.Error("saved where others can read")
	}
}

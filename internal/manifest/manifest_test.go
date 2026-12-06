package manifest

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestJournalSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "manifest.jsonl")
	m, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Record(KindDir, "/a", nil, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := m.Record(KindFile, "/a/b", map[string]string{AttrClass: ClassData}, func() error { return errors.New("disk full") }); err == nil {
		t.Fatal("change error must propagate")
	}
	seq, _ := m.Begin(KindVolume, "v", nil)
	_ = m.Done(seq)
	_ = m.MarkUndone(seq)
	_ = m.Close()

	if runtime.GOOS != "windows" {
		fi, _ := os.Stat(path)
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("manifest mode %v", fi.Mode().Perm())
		}
	}

	m, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	got := m.Entries()
	want := []State{StateDone, StatePending, StateUndone}
	if len(got) != 3 {
		t.Fatalf("entries = %+v", got)
	}
	for i, e := range got {
		if e.Seq != i+1 || e.State != want[i] {
			t.Errorf("entry %d = %+v, want state %s", i, e, want[i])
		}
	}
	if got[1].Attrs[AttrClass] != ClassData {
		t.Errorf("attrs lost: %+v", got[1])
	}
	if seq, _ := m.Begin(KindDir, "/c", nil); seq != 4 {
		t.Errorf("sequence must continue after reopen, got %d", seq)
	}
	if !m.Has(KindDir, "/a") || m.Has(KindVolume, "v") {
		t.Error("Has must see live entries only")
	}
}

func TestTornTailIgnoredCorruptMiddleReported(t *testing.T) {
	path := filepath.Join(t.TempDir(), "manifest.jsonl")
	data := `{"seq":1,"event":"begin","kind":"dir","id":"/a","time":"2026-12-06T00:00:00Z"}
garbage in the middle
{"seq":1,"event":"done","time":"2026-12-06T00:00:01Z"}
{"seq":2,"event":"begin","kind":"fi`
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if es := m.Entries(); len(es) != 1 || es[0].State != StateDone {
		t.Fatalf("entries = %+v", es)
	}
	if len(m.Corrupt) != 1 || m.Corrupt[0] != 2 {
		t.Fatalf("corrupt = %v, want [2]", m.Corrupt)
	}
}

func FuzzOpen(f *testing.F) {
	f.Add([]byte(`{"seq":1,"event":"begin","kind":"dir","id":"/a"}` + "\n"))
	f.Fuzz(func(t *testing.T, b []byte) {
		path := filepath.Join(t.TempDir(), "m")
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
		m, err := Open(path)
		if err != nil {
			return
		}
		_ = m.Entries()
		_ = m.Close()
	})
}

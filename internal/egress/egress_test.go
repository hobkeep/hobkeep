package egress

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAppendRotateAndRead(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 6, 23, 59, 59, 0, time.UTC)
	l, err := OpenLog(dir, SourceDNS)
	if err != nil {
		t.Fatal(err)
	}
	l.Now = func() time.Time { return now }
	defer l.Close()
	must := func(e Event) {
		t.Helper()
		if err := l.Append(e); err != nil {
			t.Fatal(err)
		}
	}
	must(Event{Client: "probe", Dest: "a.example", Decision: Denied, Rule: "r"})
	now = now.Add(2 * time.Second) // next UTC day
	must(Event{Client: "probe", Dest: "b.example", Decision: Allowed, Rule: "r"})

	for _, d := range []string{"2026-12-06", "2026-12-07"} {
		fi, err := os.Stat(filepath.Join(dir, "egress-dns-"+d+".jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		if os.PathSeparator == '/' && fi.Mode().Perm() != 0o600 {
			t.Fatalf("mode %v", fi.Mode().Perm())
		}
	}

	r := NewReader(dir, Filter{DeniedOnly: true})
	evs, err := r.Poll()
	if err != nil || len(evs) != 1 || evs[0].Dest != "a.example" || evs[0].Source != SourceDNS {
		t.Fatalf("denied only: %+v %v", evs, err)
	}
	if evs, _ := r.Poll(); len(evs) != 0 {
		t.Fatal("events returned twice")
	}
	all, _ := NewReader(dir, Filter{}).Poll()
	if len(all) != 2 || !all[0].Time.Before(all[1].Time) {
		t.Fatalf("all: %+v", all)
	}
}

func TestReaderWaitsForCompleteLines(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "egress-dns-2026-12-06.jsonl")
	line := `{"time":"2026-12-06T10:00:00Z","source":"dns","dest":"x","decision":"denied","rule":"r"}`
	if err := os.WriteFile(p, []byte(line[:20]), 0o600); err != nil {
		t.Fatal(err)
	}
	r := NewReader(dir, Filter{})
	if evs, _ := r.Poll(); len(evs) != 0 {
		t.Fatal("half a line was read")
	}
	f, _ := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o600)
	_, _ = f.WriteString(line[20:] + "\nnot json\n" + strings.Repeat("a", MaxLine+10) + "\n")
	f.Close()
	evs, _ := r.Poll()
	if len(evs) != 1 || evs[0].Dest != "x" || r.Skipped != 2 {
		t.Fatalf("got %+v, skipped %d", evs, r.Skipped)
	}
}

func TestPrune(t *testing.T) {
	dir := t.TempDir()
	old := filepath.Join(dir, "egress-dns-2026-10-01.jsonl")
	other := filepath.Join(dir, "egress-downloader-2026-10-01.jsonl")
	keep := filepath.Join(dir, "egress-dns-2026-11-20.jsonl")
	stranger := filepath.Join(dir, "notes.txt")
	for _, p := range []string{old, other, keep, stranger} {
		_ = os.WriteFile(p, nil, 0o600)
	}
	l, _ := OpenLog(dir, SourceDNS)
	l.Now = func() time.Time { return time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC) }
	if err := l.Append(Event{Dest: "x", Decision: Denied, Rule: "r"}); err != nil {
		t.Fatal(err)
	}
	l.Close()
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("old file kept")
	}
	for _, p := range []string{other, keep, stranger} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("%s removed", p)
		}
	}
}

func TestFollowSeesNewEvents(t *testing.T) {
	dir := t.TempDir()
	l, _ := OpenLog(dir, SourceDNS)
	defer l.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	got := make(chan Event, 1)
	go func() {
		_ = NewReader(dir, Filter{}).Follow(ctx, func(e Event) error { got <- e; return nil })
	}()
	time.Sleep(50 * time.Millisecond)
	start := time.Now()
	_ = l.Append(Event{Dest: "late.example", Decision: Denied, Rule: "r"})
	select {
	case e := <-got:
		if e.Dest != "late.example" || time.Since(start) > 2*time.Second {
			t.Fatalf("%+v after %v", e, time.Since(start))
		}
	case <-ctx.Done():
		t.Fatal("event not seen")
	}
}

func TestPrintable(t *testing.T) {
	in := "ok.example\x1b]0;pwned\x07\\x‮"
	out := Printable(in)
	if strings.ContainsAny(out, "\x1b\x07‮") || !strings.HasPrefix(out, "ok.example\\x1b") || !strings.Contains(out, `\\x`) {
		t.Fatalf("%q", out)
	}
}

func TestBadSource(t *testing.T) {
	if _, err := OpenLog(t.TempDir(), "../x"); err == nil {
		t.Fatal("accepted")
	}
}

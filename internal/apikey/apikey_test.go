package apikey

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// tokenRE mirrors the gitleaks rule in .gitleaks.toml. Built by
// concatenation so this file itself does not match it.
var tokenRE = regexp.MustCompile(`^` + "hob" + `keep_[0-9a-f]{12}_[0-9A-Za-z]{43}$`)

func TestGenerateFormat(t *testing.T) {
	seen := map[string]bool{}
	for range 200 {
		tok, err := Generate()
		if err != nil {
			t.Fatal(err)
		}
		s := tok.String()
		if len(s) != TokenLen || !tokenRE.MatchString(s) {
			t.Fatalf("bad token shape: len %d", len(s))
		}
		if seen[s] {
			t.Fatal("duplicate token")
		}
		seen[s] = true
		back, err := Parse(s)
		if err != nil || back != tok {
			t.Fatalf("round trip: %v", err)
		}
	}
}

func TestEncode62Bounds(t *testing.T) {
	zero := make([]byte, 32)
	if got := encode62(zero); got != strings.Repeat("0", secretLen) {
		t.Fatalf("zero: %s", got)
	}
	max := make([]byte, 32)
	for i := range max {
		max[i] = 0xff
	}
	if got := encode62(max); len(got) != secretLen || got[0] == '0' && got == strings.Repeat("0", secretLen) {
		t.Fatalf("max: %s", got)
	}
}

func TestParseRejects(t *testing.T) {
	tok, _ := Generate()
	good := tok.String()
	cases := map[string]string{
		"empty":        "",
		"short":        good[:len(good)-1],
		"long":         good + "a",
		"prefix":       "Hob" + good[3:],
		"sep":          good[:len(Prefix)+idLen] + "-" + good[len(Prefix)+idLen+1:],
		"upper id":     Prefix + strings.ToUpper(tok.ID) + "_" + tok.Secret,
		"bad secret":   good[:len(good)-1] + "!",
		"space":        good[:len(good)-1] + " ",
		"non-hex id":   Prefix + "zzzzzzzzzzzz_" + tok.Secret,
		"unicode tail": good[:len(good)-2] + "é",
	}
	for name, s := range cases {
		if _, err := Parse(s); !errors.Is(err, ErrMalformed) {
			t.Errorf("%s: accepted", name)
		}
	}
}

func FuzzParse(f *testing.F) {
	tok, _ := Generate()
	f.Add(tok.String())
	f.Add("")
	f.Add(Prefix)
	f.Fuzz(func(t *testing.T, s string) {
		p, err := Parse(s)
		if err != nil {
			return
		}
		if p.String() != s || !tokenRE.MatchString(s) {
			t.Fatalf("accepted %q", s)
		}
	})
}

func FuzzDecode(f *testing.F) {
	f.Add([]byte(`{"schema":1,"keys":[]}`))
	f.Add([]byte(`{"schema":1,"keys":[{"id":"0123456789ab","label":"a","sha256":"` + strings.Repeat("a", 64) + `","models":["*"],"routes":["chat"],"rate_per_min":60,"created":"2026-01-01T00:00:00Z"}]}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		fl, err := Decode(b, time.Now())
		if err != nil {
			return
		}
		for _, r := range fl.Keys {
			if r.Validate() != nil {
				t.Fatal("invalid record accepted")
			}
		}
	})
}

func newTestStore(t *testing.T) (*Store, *time.Time) {
	t.Helper()
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	s := NewStore(filepath.Join(t.TempDir(), "edge", "keys.json"))
	s.Now = func() time.Time { return now }
	return s, &now
}

func load(t *testing.T, s *Store) *Verifier {
	t.Helper()
	f, err := ReadFile(s.Path)
	if err != nil {
		t.Fatal(err)
	}
	return NewVerifier(f)
}

func TestStoreLifecycle(t *testing.T) {
	s, now := newTestStore(t)
	tok, rec, err := s.Create(CreateOptions{Label: "vscode", Models: []string{"qwen3-coder", "qwen3-coder"}})
	if err != nil {
		t.Fatal(err)
	}
	if rec.RatePerMin != DefaultRatePerMin || len(rec.Models) != 1 || len(rec.Routes) != len(DefaultRoutes) {
		t.Fatalf("defaults not applied: %+v", rec)
	}

	raw, _ := os.ReadFile(s.Path)
	if strings.Contains(string(raw), tok.Secret) {
		t.Fatal("secret stored in key file")
	}
	if fi, _ := os.Stat(s.Path); fi.Mode().Perm() != 0o600 && os.PathSeparator == '/' {
		t.Fatalf("key file mode %v", fi.Mode().Perm())
	}

	got, _, err := load(t, s).Verify(tok.String(), *now)
	if err != nil || got.ID != tok.ID {
		t.Fatalf("verify: %v", err)
	}
	wrong := tok
	wrong.Secret = strings.Repeat("A", secretLen)
	if _, id, err := load(t, s).Verify(wrong.String(), *now); !errors.Is(err, ErrBadSecret) || id != tok.ID {
		t.Fatalf("wrong secret: %v", err)
	}

	if _, _, err := s.Create(CreateOptions{Label: "vscode"}); err == nil {
		t.Fatal("duplicate active label accepted")
	}

	// Rotate with grace: both work until the grace ends.
	tok2, rec2, err := s.Rotate("vscode", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if rec2.RotatedFrom != tok.ID || rec2.Models[0] != "qwen3-coder" {
		t.Fatalf("rotate kept scope wrong: %+v", rec2)
	}
	v := load(t, s)
	if _, _, err := v.Verify(tok.String(), *now); err != nil {
		t.Fatalf("old key during grace: %v", err)
	}
	if _, _, err := v.Verify(tok.String(), now.Add(2*time.Hour)); !errors.Is(err, ErrExpired) {
		t.Fatalf("old key after grace: %v", err)
	}
	if _, _, err := v.Verify(tok2.String(), now.Add(2*time.Hour)); err != nil {
		t.Fatalf("new key: %v", err)
	}

	// During the grace period the label is ambiguous; the id is not.
	if _, err := s.Revoke("vscode"); err == nil {
		t.Fatal("ambiguous label accepted")
	}
	if _, err := s.Revoke(tok2.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := load(t, s).Verify(tok2.String(), *now); !errors.Is(err, ErrRevoked) {
		t.Fatalf("revoked key: %v", err)
	}
	if _, err := s.Revoke(tok2.ID); err != nil {
		t.Fatal("revoking twice should be fine")
	}
	if _, err := s.Revoke("nope"); err == nil {
		t.Fatal("unknown ref accepted")
	}
	if _, _, err := s.Rotate(tok2.ID, 0); err == nil {
		t.Fatal("rotating a revoked key accepted")
	}
}

func TestRotateWithoutGraceRevokes(t *testing.T) {
	s, now := newTestStore(t)
	tok, _, _ := s.Create(CreateOptions{Label: "a", TTL: 48 * time.Hour})
	tok2, rec2, err := s.Rotate("a", 0)
	if err != nil {
		t.Fatal(err)
	}
	if rec2.Expires == nil || !rec2.Expires.Equal(now.Add(48*time.Hour)) {
		t.Fatalf("rotated key lost its lifetime: %+v", rec2.Expires)
	}
	v := load(t, s)
	if _, _, err := v.Verify(tok.String(), *now); !errors.Is(err, ErrRevoked) {
		t.Fatalf("old: %v", err)
	}
	if _, _, err := v.Verify(tok2.String(), *now); err != nil {
		t.Fatalf("new: %v", err)
	}
}

func TestCreateValidation(t *testing.T) {
	s, _ := newTestStore(t)
	bad := []CreateOptions{
		{Label: ""},
		{Label: "-x"},
		{Label: "has space"},
		{Label: strings.Repeat("a", 65)},
		{Label: "a", Models: []string{"bad model"}},
		{Label: "a", Routes: []string{"admin"}},
		{Label: "a", RatePerMin: -1},
		{Label: "a", TTL: -time.Second},
	}
	for _, o := range bad {
		if _, _, err := s.Create(o); err == nil {
			t.Errorf("accepted %+v", o)
		}
	}
	_, rec, err := s.Create(CreateOptions{Label: "a", Models: []string{"x", All}})
	if err != nil || len(rec.Models) != 1 || rec.Models[0] != All {
		t.Fatalf("wildcard not collapsed: %+v %v", rec.Models, err)
	}
}

func TestCorruptFileIsNotOverwritten(t *testing.T) {
	s, _ := newTestStore(t)
	if _, _, err := s.Create(CreateOptions{Label: "a"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.Path, []byte(`{"schema":1,"keys":[{"id":"x"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Create(CreateOptions{Label: "b"}); err == nil {
		t.Fatal("wrote over a corrupt file")
	}
	b, _ := os.ReadFile(s.Path)
	if !strings.Contains(string(b), `"id":"x"`) {
		t.Fatal("corrupt file was replaced")
	}
}

func TestDecodeRejects(t *testing.T) {
	now := time.Now()
	rec := Record{ID: "0123456789ab", Label: "a", Hash: strings.Repeat("a", 64), Models: []string{All}, Routes: []string{RouteChat}, RatePerMin: 60, Created: now}
	enc := func(f File) []byte { b, _ := json.Marshal(f); return b }
	dupID := rec
	dupID.Label = "b"
	cases := map[string][]byte{
		"schema":        enc(File{Schema: 2}),
		"dup id":        enc(File{Schema: 1, Keys: []Record{rec, dupID}}),
		"unknown":       []byte(`{"schema":1,"keys":[],"extra":1}`),
		"trailing":      append(enc(File{Schema: 1}), []byte(` {}`)...),
		"no models":     enc(File{Schema: 1, Keys: []Record{{ID: rec.ID, Label: "a", Hash: rec.Hash, Routes: rec.Routes, RatePerMin: 1}}}),
		"upper hash":    enc(File{Schema: 1, Keys: []Record{{ID: rec.ID, Label: "a", Hash: strings.Repeat("A", 64), Models: rec.Models, Routes: rec.Routes, RatePerMin: 1}}}),
		"zero rate":     enc(File{Schema: 1, Keys: []Record{{ID: rec.ID, Label: "a", Hash: rec.Hash, Models: rec.Models, Routes: rec.Routes}}}),
		"bad route":     enc(File{Schema: 1, Keys: []Record{{ID: rec.ID, Label: "a", Hash: rec.Hash, Models: rec.Models, Routes: []string{"x"}, RatePerMin: 1}}}),
		"not an object": []byte(`[]`),
	}
	for name, b := range cases {
		if _, err := Decode(b, now); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestConcurrentWriters(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "keys.json")
	var wg sync.WaitGroup
	errs := make(chan error, 20)
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, err := NewStore(path).Create(CreateOptions{Label: "app" + string(rune('a'+i))})
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	recs, err := NewStore(path).List()
	if err != nil || len(recs) != 20 {
		t.Fatalf("lost writes: %d keys, %v", len(recs), err)
	}
}

func TestMissingFileIsEmpty(t *testing.T) {
	f, err := ReadFile(filepath.Join(t.TempDir(), "none.json"))
	if err != nil || len(f.Keys) != 0 {
		t.Fatalf("%v %v", f, err)
	}
}

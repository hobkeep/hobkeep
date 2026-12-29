package tufrepo

import (
	"context"
	"crypto"
	"crypto/ed25519"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hobkeep/hobkeep/internal/bundle"
)

var t0 = time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

type keys struct {
	root1, root2, targets, snapshot, timestamp ed25519.PrivateKey
}

func newKeys(t *testing.T) keys {
	t.Helper()
	dir := t.TempDir()
	load := func(name string) ed25519.PrivateKey {
		p := filepath.Join(dir, name+".pem")
		if _, err := GenerateKey(p, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := GenerateKey(p, nil); err == nil {
			t.Fatal("GenerateKey overwrote a key")
		}
		k, err := LoadKey(p, nil)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	return keys{load("root1"), load("root2"), load("targets"), load("snapshot"), load("timestamp")}
}

func (k keys) signing() SigningKeys {
	return SigningKeys{Targets: k.targets, Snapshot: k.snapshot, Timestamp: k.timestamp}
}

func initRepo(t *testing.T, k keys) string {
	t.Helper()
	dir := t.TempDir()
	err := InitRoot(dir, RootKeys{
		Root:      []crypto.PublicKey{k.root1.Public(), k.root2.Public()},
		Signers:   []crypto.Signer{k.root1, k.root2},
		Targets:   k.targets.Public(),
		Snapshot:  k.snapshot.Public(),
		Timestamp: k.timestamp.Public(),
	}, t0)
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func builtinCatalog(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "catalog", "catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// check runs the real client (internal/bundle) against dir served over TLS.
func check(t *testing.T, dir, state string, now time.Time) (bundle.Status, error) {
	t.Helper()
	srv := httptest.NewTLSServer(http.StripPrefix("/data", http.FileServer(http.Dir(dir))))
	defer srv.Close()
	c := srv.Client()
	tr := c.Transport.(*http.Transport).Clone()
	tr.DialContext = func(ctx context.Context, n, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, n, srv.Listener.Addr().String())
	}
	c.Transport = tr
	root, err := os.ReadFile(filepath.Join(dir, "metadata", "1.root.json"))
	if err != nil {
		t.Fatal(err)
	}
	return bundle.Check(context.Background(), state, bundle.Options{
		Root: root, URL: "https://example.com/data", Client: c, Now: func() time.Time { return now },
	})
}

func TestPublishIsReadByTheClient(t *testing.T) {
	k := newKeys(t)
	dir := initRepo(t, k)
	state := t.TempDir()
	cat := builtinCatalog(t)

	if err := Publish(dir, cat, k.signing(), t0); err != nil {
		t.Fatal(err)
	}
	st, err := check(t, dir, state, t0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if st.Version != 1 {
		t.Fatalf("targets version %d", st.Version)
	}

	// A second publish bumps every version, and the client follows it.
	if err := Publish(dir, cat, k.signing(), t0.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	st, err = check(t, dir, state, t0.Add(25*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if st.Version != 2 {
		t.Fatalf("targets version %d after a second publish", st.Version)
	}
}

func TestRefreshKeepsTheCatalogFresh(t *testing.T) {
	k := newKeys(t)
	dir := initRepo(t, k)
	state := t.TempDir()
	if err := Publish(dir, builtinCatalog(t), k.signing(), t0); err != nil {
		t.Fatal(err)
	}
	// Ten days on, the timestamp has expired.
	later := t0.Add(10 * 24 * time.Hour)
	if _, err := check(t, dir, state, later); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("expired timestamp: %v", err)
	}
	if err := Refresh(dir, SigningKeys{Timestamp: k.timestamp}, later.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	st, err := check(t, dir, state, later)
	if err != nil {
		t.Fatal(err)
	}
	if st.Stale(later) {
		t.Fatal("stale after a refresh")
	}
}

// The daily job keeps the catalog valid for as long as the targets last,
// with no release in between.
func TestRefreshRenewsTheSnapshot(t *testing.T) {
	k := newKeys(t)
	dir := initRepo(t, k)
	state := t.TempDir()
	if err := Publish(dir, builtinCatalog(t), k.signing(), t0); err != nil {
		t.Fatal(err)
	}
	online := k.signing()
	online.Targets = nil
	day := 24 * time.Hour
	for d := day; d < TargetsExpiry-day; d += day {
		if err := Refresh(dir, online, t0.Add(d)); err != nil {
			t.Fatalf("day %d: %v", d/day, err)
		}
		if _, err := check(t, dir, state, t0.Add(d+12*time.Hour)); err != nil {
			t.Fatalf("day %d: %v", d/day, err)
		}
	}
	if v, _ := latest(dir, "targets"); v != 1 {
		t.Errorf("targets version %d", v)
	}
	if v, _ := latest(dir, "snapshot"); v < 5 {
		t.Errorf("snapshot renewed only to version %d", v)
	}
	// Without the key it still refreshes the timestamp, and says why it
	// did not renew the snapshot.
	before, _ := latest(dir, "snapshot")
	ts := SigningKeys{Timestamp: k.timestamp}
	var err error
	for d := TargetsExpiry - day; err == nil && d < TargetsExpiry+40*day; d += day {
		err = Refresh(dir, ts, t0.Add(d))
	}
	if err == nil || !strings.Contains(err.Error(), "snapshot key") {
		t.Errorf("no warning: %v", err)
	}
	if after, _ := latest(dir, "snapshot"); after != before {
		t.Error("renewed the snapshot without its key")
	}
}

func TestWrongKeysAreRefusedByTheClient(t *testing.T) {
	k := newKeys(t)
	dir := initRepo(t, k)
	bad := k.signing()
	bad.Targets = k.timestamp // a key the root does not name for targets
	if err := Publish(dir, builtinCatalog(t), bad, t0); err == nil || !strings.Contains(err.Error(), "not the targets key") {
		t.Fatalf("release accepted targets signed with the wrong key: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "metadata", "1.targets.json")); err == nil {
		t.Fatal("refused targets were written")
	}
}

func TestPublishRefusesBadInput(t *testing.T) {
	k := newKeys(t)
	if err := Publish(t.TempDir(), builtinCatalog(t), k.signing(), t0); err == nil {
		t.Fatal("published without a root")
	}
	dir := initRepo(t, k)
	if err := Publish(dir, []byte(`{"unknown": 1}`), k.signing(), t0); err == nil {
		t.Fatal("published a catalog the client would refuse")
	}
	if err := InitRoot(dir, RootKeys{
		Root: []crypto.PublicKey{k.root1.Public()}, Signers: []crypto.Signer{k.root1},
		Targets: k.targets.Public(), Snapshot: k.snapshot.Public(), Timestamp: k.timestamp.Public(),
	}, t0); err == nil {
		t.Fatal("overwrote an existing root")
	}
}

func TestReleaseChecksOfflineTargets(t *testing.T) {
	k := newKeys(t)
	dir := initRepo(t, k)
	cat := builtinCatalog(t)
	signed, err := SignTargets(dir, cat, k.targets, t0)
	if err != nil {
		t.Fatal(err)
	}

	other := []byte(strings.Replace(string(cat), `"published": "`, `"published": "2`, 1))
	if err := Release(dir, signed, other, k.signing(), t0); err == nil || !strings.Contains(err.Error(), "not the one") {
		t.Fatalf("a different catalog was released: %v", err)
	}
	if err := Release(dir, signed, cat, k.signing(), t0.Add(TargetsExpiry+time.Hour)); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("expired targets were released: %v", err)
	}
	if err := Release(dir, signed, cat, k.signing(), t0); err != nil {
		t.Fatal(err)
	}
	// The same signed targets again: not the next version.
	if err := Release(dir, signed, cat, k.signing(), t0); err == nil || !strings.Contains(err.Error(), "version") {
		t.Fatalf("a replayed targets version was released: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "metadata", "1.targets.json"))
	if err != nil || string(b) != string(signed) {
		t.Fatal("the offline-signed targets were not written byte for byte")
	}
	if _, err := check(t, dir, t.TempDir(), t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
}

func TestEncryptedKeys(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "root.pem")
	if _, err := GenerateKey(p, []byte("too short")); err == nil {
		t.Fatal("a short passphrase was accepted")
	}
	pass := []byte("correct horse battery staple")
	pub, err := GenerateKey(p, pass)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	if strings.Contains(string(b), "BEGIN PRIVATE KEY") {
		t.Fatal("key written in the clear")
	}
	if enc, err := IsEncrypted(p); err != nil || !enc {
		t.Fatalf("IsEncrypted: %v %v", enc, err)
	}
	if _, err := LoadKey(p, nil); err == nil {
		t.Fatal("an encrypted key loaded without a passphrase")
	}
	wrong := func() ([]byte, error) { return []byte("wrong horse battery staple"), nil }
	if _, err := LoadKey(p, wrong); err == nil || !strings.Contains(err.Error(), "wrong passphrase") {
		t.Fatalf("wrong passphrase: %v", err)
	}
	k, err := LoadKey(p, func() ([]byte, error) { return pass, nil })
	if err != nil {
		t.Fatal(err)
	}
	if !k.Public().(ed25519.PublicKey).Equal(pub) {
		t.Fatal("decrypted key does not match")
	}
}

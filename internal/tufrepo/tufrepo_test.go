package tufrepo

import (
	"context"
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
		if _, err := GenerateKey(p); err != nil {
			t.Fatal(err)
		}
		if _, err := GenerateKey(p); err == nil {
			t.Fatal("GenerateKey overwrote a key")
		}
		k, err := LoadKey(p)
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
		Root:      []ed25519.PrivateKey{k.root1, k.root2},
		Targets:   k.targets.Public().(ed25519.PublicKey),
		Snapshot:  k.snapshot.Public().(ed25519.PublicKey),
		Timestamp: k.timestamp.Public().(ed25519.PublicKey),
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
	if err := Refresh(dir, k.timestamp, later.Add(-time.Hour)); err != nil {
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

func TestWrongKeysAreRefusedByTheClient(t *testing.T) {
	k := newKeys(t)
	dir := initRepo(t, k)
	bad := k.signing()
	bad.Targets = k.timestamp // signed with a key root does not name for targets
	if err := Publish(dir, builtinCatalog(t), bad, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := check(t, dir, t.TempDir(), t0.Add(time.Hour)); err == nil {
		t.Fatal("targets signed with the wrong key were accepted")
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
	if err := InitRoot(dir, RootKeys{Root: []ed25519.PrivateKey{k.root1}}, t0); err == nil {
		t.Fatal("overwrote an existing root")
	}
}

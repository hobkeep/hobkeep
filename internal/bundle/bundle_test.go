package bundle

import (
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sigstore/sigstore/pkg/signature"
	"github.com/theupdateframework/go-tuf/v2/metadata"
)

var t0 = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

// repo is a TUF repository served over TLS as https://example.com/data.
type repo struct {
	t        *testing.T
	mu       sync.Mutex
	files    map[string][]byte
	keys     map[string]ed25519.PrivateKey
	root     *metadata.Metadata[metadata.RootType]
	targets  *metadata.Metadata[metadata.TargetsType]
	snapshot *metadata.Metadata[metadata.SnapshotType]
	ts       *metadata.Metadata[metadata.TimestampType]
	srv      *httptest.Server
}

func newRepo(t *testing.T) *repo {
	r := &repo{t: t, files: map[string][]byte{}, keys: map[string]ed25519.PrivateKey{}}
	r.root = metadata.Root(t0.AddDate(1, 0, 0))
	for _, role := range []string{metadata.ROOT, metadata.TARGETS, metadata.SNAPSHOT, metadata.TIMESTAMP} {
		_, k, _ := ed25519.GenerateKey(nil)
		r.keys[role] = k
		pub, err := metadata.KeyFromPublicKey(k.Public())
		if err != nil {
			t.Fatal(err)
		}
		if err := r.root.Signed.AddKey(pub, role); err != nil {
			t.Fatal(err)
		}
	}
	r.sign(r.root, metadata.ROOT)
	r.put("metadata/1.root.json", r.root)
	r.targets = metadata.Targets(t0.AddDate(0, 3, 0))
	r.targets.Signed.Version = 0
	r.snapshot = metadata.Snapshot(t0.AddDate(0, 1, 0))
	r.snapshot.Signed.Version = 0
	r.ts = metadata.Timestamp(t0.AddDate(0, 0, 7))
	r.ts.Signed.Version = 0
	r.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		b, ok := r.files[strings.TrimPrefix(req.URL.Path, "/data/")]
		r.mu.Unlock()
		if !ok {
			http.NotFound(w, req)
			return
		}
		_, _ = w.Write(b)
	}))
	t.Cleanup(r.srv.Close)
	return r
}

type signable interface {
	Sign(signature.Signer) (*metadata.Signature, error)
	ClearSignatures()
	ToBytes(bool) ([]byte, error)
}

func (r *repo) sign(m signable, role string) {
	m.ClearSignatures()
	s, err := signature.LoadSigner(r.keys[role], crypto.Hash(0))
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := m.Sign(s); err != nil {
		r.t.Fatal(err)
	}
}

func (r *repo) put(name string, m signable) {
	b, err := m.ToBytes(false)
	if err != nil {
		r.t.Fatal(err)
	}
	r.mu.Lock()
	r.files[name] = b
	r.mu.Unlock()
}

// publish signs a new targets, snapshot and timestamp carrying catalog.
func (r *repo) publish(cat []byte, tsExpires time.Time) {
	sum := sha256.Sum256(cat)
	tf, err := metadata.TargetFile().FromBytes(TargetCatalog, cat, "sha256")
	if err != nil {
		r.t.Fatal(err)
	}
	r.mu.Lock()
	r.files["targets/"+hex.EncodeToString(sum[:])+"."+TargetCatalog] = cat
	r.mu.Unlock()
	r.targets.Signed.Version++
	r.targets.Signed.Targets[TargetCatalog] = tf
	r.sign(r.targets, metadata.TARGETS)
	r.put(fmt.Sprintf("metadata/%d.targets.json", r.targets.Signed.Version), r.targets)
	r.snapshot.Signed.Version++
	r.snapshot.Signed.Meta["targets.json"] = metadata.MetaFile(r.targets.Signed.Version)
	r.sign(r.snapshot, metadata.SNAPSHOT)
	r.put(fmt.Sprintf("metadata/%d.snapshot.json", r.snapshot.Signed.Version), r.snapshot)
	r.ts.Signed.Version++
	r.ts.Signed.Expires = tsExpires
	r.ts.Signed.Meta["snapshot.json"] = metadata.MetaFile(r.snapshot.Signed.Version)
	r.sign(r.ts, metadata.TIMESTAMP)
	r.put("metadata/timestamp.json", r.ts)
}

func (r *repo) rootBytes() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.files["metadata/1.root.json"]
}

func (r *repo) opts(now time.Time) Options {
	c := r.srv.Client()
	tr := c.Transport.(*http.Transport).Clone()
	tr.DialContext = func(ctx context.Context, n, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, n, r.srv.Listener.Addr().String())
	}
	c.Transport = tr
	return Options{Root: r.rootBytes(), URL: "https://example.com/data", Client: c, Now: func() time.Time { return now }}
}

func catalogJSON(published, id string) []byte {
	return []byte(fmt.Sprintf(`{"schema":1,"published":%q,"sources":[{"id":"hf","base":"https://huggingface.co","hosts":["huggingface.co"]}],
"models":[{"id":%q,"name":"M","tasks":["chat"],"licence":{"id":"MIT","url":"https://example.com/l","requires_acceptance":false},
"files":[{"name":"%s.gguf","source":"hf","repo":"org/repo","revision":"0123456789abcdef0123456789abcdef01234567","path":"m.gguf","sha256":"%s","size":10}]}]}`,
		published, id, id, strings.Repeat("a", 64)))
}

func hkHome(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "hk")
	if err := os.MkdirAll(filepath.Join(root, "state"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "logs"), 0o700); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestCheckAndCatalog(t *testing.T) {
	r := newRepo(t)
	r.publish(catalogJSON("2099-01-01", "new-model"), t0.AddDate(0, 0, 7))
	root := hkHome(t)
	st, err := Check(context.Background(), root, r.opts(t0))
	if err != nil {
		t.Fatal(err)
	}
	if st.Version != 1 || st.Published != "2099-01-01" || !st.Expires.Equal(t0.AddDate(0, 0, 7)) || st.LastError != "" {
		t.Fatalf("status %+v", st)
	}
	cat, src, stale, err := Catalog(root, t0)
	if err != nil || src != "signed" || stale || cat.Models[0].ID != "new-model" {
		t.Fatalf("catalog %v %s %v %v", cat, src, stale, err)
	}
	// Past the timestamp's expiry the catalog is still used, but stale.
	if _, _, stale, _ := Catalog(root, t0.AddDate(0, 0, 8)); !stale {
		t.Fatal("not stale after expiry")
	}
	logs, _ := filepath.Glob(filepath.Join(root, "logs", "egress", "egress-updater-*.jsonl"))
	if len(logs) != 1 {
		t.Fatalf("egress logs %v", logs)
	}
	if b, _ := os.ReadFile(logs[0]); !strings.Contains(string(b), `"dest":"example.com"`) || !strings.Contains(string(b), "timestamp.json: HTTP 200") {
		t.Fatalf("egress log: %s", b)
	}
}

func TestBuiltinWhenOlderOrMissing(t *testing.T) {
	root := hkHome(t)
	if _, src, _, err := Catalog(root, t0); err != nil || src != "built-in" {
		t.Fatalf("%s %v", src, err)
	}
	r := newRepo(t)
	r.publish(catalogJSON("2000-01-01", "old"), t0.AddDate(0, 0, 7))
	if _, err := Check(context.Background(), root, r.opts(t0)); err != nil {
		t.Fatal(err)
	}
	if _, src, _, _ := Catalog(root, t0); src != "built-in" {
		t.Fatalf("an older signed catalog won: %s", src)
	}
}

func TestRefusals(t *testing.T) {
	ctx := context.Background()

	t.Run("expired timestamp keeps last good", func(t *testing.T) {
		r := newRepo(t)
		root := hkHome(t)
		r.publish(catalogJSON("2099-01-01", "first"), t0.AddDate(0, 0, 7))
		if _, err := Check(ctx, root, r.opts(t0)); err != nil {
			t.Fatal(err)
		}
		// A freeze: the server keeps serving the old, validly signed
		// metadata after it expired.
		st, err := Check(ctx, root, r.opts(t0.AddDate(0, 0, 8)))
		if err == nil || !strings.Contains(err.Error(), "expired") || !strings.Contains(st.LastError, "expired") {
			t.Fatalf("freeze accepted: %v", err)
		}
		if cat, _, stale, _ := Catalog(root, t0.AddDate(0, 0, 8)); cat.Models[0].ID != "first" || !stale {
			t.Fatal("last good catalog lost or not stale")
		}
	})

	t.Run("wrong key", func(t *testing.T) {
		r := newRepo(t)
		r.publish(catalogJSON("2099-01-01", "first"), t0.AddDate(0, 0, 7))
		_, other, _ := ed25519.GenerateKey(nil)
		r.keys[metadata.TARGETS] = other
		r.publish(catalogJSON("2099-01-02", "evil"), t0.AddDate(0, 0, 7))
		root := hkHome(t)
		if _, err := Check(ctx, root, r.opts(t0)); err == nil {
			t.Fatal("targets signed by an unknown key accepted")
		}
		if _, src, _, _ := Catalog(root, t0); src != "built-in" {
			t.Fatal("a refused catalog was kept")
		}
	})

	t.Run("rollback", func(t *testing.T) {
		r := newRepo(t)
		root := hkHome(t)
		r.publish(catalogJSON("2099-01-01", "v1"), t0.AddDate(0, 0, 7))
		old := map[string][]byte{}
		for k, v := range r.files {
			old[k] = v
		}
		r.publish(catalogJSON("2099-01-02", "v2"), t0.AddDate(0, 0, 7))
		if _, err := Check(ctx, root, r.opts(t0)); err != nil {
			t.Fatal(err)
		}
		r.mu.Lock()
		r.files = old
		r.mu.Unlock()
		if _, err := Check(ctx, root, r.opts(t0)); err == nil {
			t.Fatal("rollback to an older timestamp accepted")
		}
		if cat, _, _, _ := Catalog(root, t0); cat.Models[0].ID != "v2" {
			t.Fatal("rollback replaced the catalog")
		}
	})

	t.Run("tampered target", func(t *testing.T) {
		r := newRepo(t)
		cat := catalogJSON("2099-01-01", "first")
		r.publish(cat, t0.AddDate(0, 0, 7))
		sum := sha256.Sum256(cat)
		r.files["targets/"+hex.EncodeToString(sum[:])+"."+TargetCatalog] = catalogJSON("2099-01-01", "evil")
		root := hkHome(t)
		if _, err := Check(ctx, root, r.opts(t0)); err == nil {
			t.Fatal("tampered target accepted")
		}
	})

	t.Run("signed but invalid catalog", func(t *testing.T) {
		r := newRepo(t)
		r.publish([]byte(`{"schema":1,"published":"2099-01-01","sources":[],"models":[],"evil":true}`), t0.AddDate(0, 0, 7))
		root := hkHome(t)
		if _, err := Check(ctx, root, r.opts(t0)); err == nil || !strings.Contains(err.Error(), "refused") {
			t.Fatalf("invalid catalog: %v", err)
		}
	})

	t.Run("off-host repository", func(t *testing.T) {
		r := newRepo(t)
		r.publish(catalogJSON("2099-01-01", "first"), t0.AddDate(0, 0, 7))
		o := r.opts(t0)
		o.URL = "http://example.com/data"
		if _, err := Check(ctx, hkHome(t), o); err == nil {
			t.Fatal("http repository accepted")
		}
	})

	t.Run("not configured", func(t *testing.T) {
		if _, err := Check(ctx, hkHome(t), Options{Root: []byte{}}); err != ErrNotConfigured {
			t.Fatalf("err = %v", err)
		}
	})
}

// TestRootRotation replaces the root and timestamp keys with root v2,
// signed by the old and the new root key, and checks that a client that
// only knows root v1 follows it, and keeps trusting v2 afterwards.
func TestRootRotation(t *testing.T) {
	r := newRepo(t)
	root := hkHome(t)
	r.publish(catalogJSON("2099-01-01", "v1"), t0.AddDate(0, 0, 7))
	o := r.opts(t0) // trusts root v1
	if _, err := Check(context.Background(), root, o); err != nil {
		t.Fatal(err)
	}

	oldRoot := r.keys[metadata.ROOT]
	_, newRoot, _ := ed25519.GenerateKey(nil)
	_, newTS, _ := ed25519.GenerateKey(nil)
	for role, k := range map[string]ed25519.PrivateKey{metadata.ROOT: newRoot, metadata.TIMESTAMP: newTS} {
		for _, id := range r.root.Signed.Roles[role].KeyIDs {
			if err := r.root.Signed.RevokeKey(id, role); err != nil {
				t.Fatal(err)
			}
		}
		pub, _ := metadata.KeyFromPublicKey(k.Public())
		if err := r.root.Signed.AddKey(pub, role); err != nil {
			t.Fatal(err)
		}
	}
	r.root.Signed.Version = 2
	r.root.ClearSignatures()
	for _, k := range []ed25519.PrivateKey{oldRoot, newRoot} {
		s, _ := signature.LoadSigner(k, crypto.Hash(0))
		if _, err := r.root.Sign(s); err != nil {
			t.Fatal(err)
		}
	}
	r.put("metadata/2.root.json", r.root)
	r.keys[metadata.ROOT], r.keys[metadata.TIMESTAMP] = newRoot, newTS
	r.publish(catalogJSON("2099-01-02", "v2"), t0.AddDate(0, 0, 7))

	if _, err := Check(context.Background(), root, o); err != nil {
		t.Fatal(err)
	}
	if cat, _, _, _ := Catalog(root, t0); cat.Models[0].ID != "v2" {
		t.Fatal("did not follow the rotation")
	}
	b, err := os.ReadFile(filepath.Join(root, "state", "bundle", "metadata", "root.json"))
	if err != nil {
		t.Fatal(err)
	}
	if m, err := metadata.Root().FromBytes(b); err != nil || m.Signed.Version != 2 {
		t.Fatalf("persisted root: %v", err)
	}
	// A timestamp signed by a key root v2 does not list is refused.
	r.keys[metadata.TIMESTAMP] = oldRoot
	r.publish(catalogJSON("2099-01-03", "v3"), t0.AddDate(0, 0, 7))
	if _, err := Check(context.Background(), root, o); err == nil {
		t.Fatal("timestamp signed with a revoked key accepted")
	}
}

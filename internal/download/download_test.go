package download

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hobkeep/hobkeep/internal/egress"
)

// The test server's certificate is valid for example.com; every dial goes
// to the test server, so URLs use real-looking hosts.
const host = "example.com"

type rig struct {
	t      *testing.T
	srv    *httptest.Server
	dir    string
	logDir string
	opts   Options
	data   []byte
	file   File
	hits   atomic.Int32
}

func newRig(t *testing.T, handler func(r *rig) http.HandlerFunc) *rig {
	t.Helper()
	r := &rig{t: t, dir: t.TempDir(), logDir: t.TempDir()}
	r.data = []byte(strings.Repeat("GGUF-model-bytes-", 20000))
	sum := sha256.Sum256(r.data)
	r.file = File{Name: "tiny.gguf", URL: "https://" + host + "/org/repo/resolve/0123456789abcdef0123456789abcdef01234567/tiny.gguf",
		SHA256: hex.EncodeToString(sum[:]), Size: int64(len(r.data))}
	r.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.hits.Add(1)
		handler(r)(w, req)
	}))
	t.Cleanup(r.srv.Close)
	c := r.srv.Client()
	tr := c.Transport.(*http.Transport).Clone()
	addr := r.srv.Listener.Addr().String()
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
	c.Transport = tr
	log, err := egress.OpenLog(r.logDir, egress.SourceDownloader)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = log.Close() })
	r.opts = Options{Allow: []string{host, "cdn.example.com"}, Log: log, Client: c, Stall: 2 * time.Second}
	return r
}

func serveFile(r *rig) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		http.ServeContent(w, req, "tiny.gguf", time.Time{}, strings.NewReader(string(r.data)))
	}
}

func (r *rig) fetch() (Result, error) {
	return Fetch(context.Background(), r.file, r.dir, r.opts)
}

func (r *rig) logText() string {
	b, _ := os.ReadFile(filepath.Join(r.logDir, fmt.Sprintf("egress-downloader-%s.jsonl", time.Now().UTC().Format("2006-01-02"))))
	return string(b)
}

func (r *rig) noFinal() {
	r.t.Helper()
	if _, err := os.Stat(filepath.Join(r.dir, r.file.Name)); !os.IsNotExist(err) {
		r.t.Fatal("an unverified file reached the models folder")
	}
}

func TestFetchVerifies(t *testing.T) {
	r := newRig(t, serveFile)
	res, err := r.fetch()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(res.Path)
	if string(b) != string(r.data) || res.Bytes != r.file.Size {
		t.Fatalf("bytes differ or count %d", res.Bytes)
	}
	if fi, _ := os.Stat(res.Path); runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode().Perm())
	}
	if !strings.Contains(r.logText(), `"decision":"allowed"`) || !strings.Contains(r.logText(), "tiny.gguf: verified") {
		t.Fatalf("egress log: %s", r.logText())
	}
	// Again: verified in place, no connection.
	before := r.hits.Load()
	res, err = r.fetch()
	if err != nil || !res.Already || r.hits.Load() != before {
		t.Fatalf("second fetch: %+v %v", res, err)
	}
}

func TestFetchWrongHash(t *testing.T) {
	r := newRig(t, serveFile)
	r.file.SHA256 = strings.Repeat("ab", 32)
	if _, err := r.fetch(); err == nil || !strings.Contains(err.Error(), "SHA-256 mismatch") {
		t.Fatalf("err = %v", err)
	}
	r.noFinal()
	if _, err := os.Stat(filepath.Join(r.dir, ".tiny.gguf.part")); !os.IsNotExist(err) {
		t.Fatal("mismatched bytes kept")
	}
}

func TestFetchOversized(t *testing.T) {
	r := newRig(t, func(r *rig) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(r.data)
			_, _ = w.Write([]byte("extra bytes past the catalog size"))
		}
	})
	if _, err := r.fetch(); err == nil || !strings.Contains(err.Error(), "more than") {
		t.Fatalf("err = %v", err)
	}
	r.noFinal()
}

func TestFetchWrongContentLength(t *testing.T) {
	r := newRig(t, serveFile)
	r.file.Size--
	if _, err := r.fetch(); err == nil || !strings.Contains(err.Error(), "catalog says") {
		t.Fatalf("err = %v", err)
	}
	r.noFinal()
}

func TestFetchTruncatedThenResumed(t *testing.T) {
	var cut atomic.Bool
	cut.Store(true)
	r := newRig(t, func(r *rig) http.HandlerFunc {
		return func(w http.ResponseWriter, req *http.Request) {
			if cut.Load() && req.Header.Get("Range") == "" {
				// Announce the full length, send half, drop the connection.
				w.Header().Set("Content-Length", fmt.Sprint(len(r.data)))
				_, _ = w.Write(r.data[:len(r.data)/2])
				w.(http.Flusher).Flush()
				panic(http.ErrAbortHandler)
			}
			serveFile(r)(w, req)
		}
	})
	if _, err := r.fetch(); err == nil || !strings.Contains(err.Error(), "resume") {
		t.Fatalf("first: %v", err)
	}
	r.noFinal()
	cut.Store(false)
	res, err := r.fetch()
	if err != nil {
		t.Fatal(err)
	}
	if !res.Resumed || res.Bytes >= r.file.Size {
		t.Fatalf("not resumed: %+v", res)
	}
	b, _ := os.ReadFile(res.Path)
	if string(b) != string(r.data) {
		t.Fatal("resumed file differs")
	}
}

func TestFetchResumeIgnoredRestarts(t *testing.T) {
	r := newRig(t, func(r *rig) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(r.data) } // never honours Range
	})
	if err := os.WriteFile(filepath.Join(r.dir, ".tiny.gguf.part"), []byte("garbage that is not the model"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.fetch(); err != nil {
		t.Fatal(err)
	}
}

func TestFetchBadContentRange(t *testing.T) {
	r := newRig(t, func(r *rig) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(r.data)-1, len(r.data)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(r.data)
		}
	})
	if err := os.WriteFile(filepath.Join(r.dir, ".tiny.gguf.part"), r.data[:100], 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.fetch(); err == nil || !strings.Contains(err.Error(), "range") {
		t.Fatalf("err = %v", err)
	}
	r.noFinal()
}

func TestFetchRedirects(t *testing.T) {
	r := newRig(t, func(r *rig) http.HandlerFunc {
		return func(w http.ResponseWriter, req *http.Request) {
			switch req.Host {
			case host:
				to := req.URL.Query().Get("to")
				if to == "" {
					to = "https://cdn.example.com/blob"
				}
				http.Redirect(w, req, to, http.StatusFound)
			default:
				serveFile(r)(w, req)
			}
		}
	})
	// To an allowlisted CDN: fine.
	if _, err := r.fetch(); err != nil {
		t.Fatal(err)
	}
	if l := r.logText(); !strings.Contains(l, `"dest":"`+host+`"`) || !strings.Contains(l, "redirect to cdn.example.com") {
		t.Fatalf("allowed redirect hop not logged: %s", l)
	}
	_ = os.Remove(filepath.Join(r.dir, r.file.Name))
	for _, to := range []string{"https://evil.example.org/blob", "http://cdn.example.com/blob", "https://cdn.example.com:8443/blob"} {
		f := r.file
		f.URL += "?to=" + to
		if _, err := Fetch(context.Background(), f, r.dir, r.opts); err == nil || !strings.Contains(err.Error(), "redirect") {
			t.Fatalf("redirect to %s: %v", to, err)
		}
		r.noFinal()
	}
	if !strings.Contains(r.logText(), `"decision":"denied"`) {
		t.Fatalf("denied redirect not logged: %s", r.logText())
	}
}

func TestFetchStall(t *testing.T) {
	r := newRig(t, func(r *rig) http.HandlerFunc {
		return func(w http.ResponseWriter, req *http.Request) {
			w.Header().Set("Content-Length", fmt.Sprint(len(r.data)))
			_, _ = w.Write(r.data[:10])
			w.(http.Flusher).Flush()
			<-req.Context().Done()
		}
	})
	r.opts.Stall = 200 * time.Millisecond
	if _, err := r.fetch(); err == nil || !strings.Contains(err.Error(), "no data") {
		t.Fatalf("err = %v", err)
	}
}

func TestValidate(t *testing.T) {
	ok := File{Name: "m.gguf", URL: "https://example.com/r/m.gguf", SHA256: strings.Repeat("a", 64), Size: 10}
	if err := ok.Validate([]string{host}); err != nil {
		t.Fatal(err)
	}
	for name, f := range map[string]File{
		"pickle":      {Name: "m.bin", URL: ok.URL, SHA256: ok.SHA256, Size: 10},
		"ckpt":        {Name: "m.ckpt", URL: ok.URL, SHA256: ok.SHA256, Size: 10},
		"traversal":   {Name: "../m.gguf", URL: ok.URL, SHA256: ok.SHA256, Size: 10},
		"hidden":      {Name: ".m.gguf", URL: ok.URL, SHA256: ok.SHA256, Size: 10},
		"http":        {Name: "m.gguf", URL: "http://example.com/m.gguf", SHA256: ok.SHA256, Size: 10},
		"off-list":    {Name: "m.gguf", URL: "https://example.org/m.gguf", SHA256: ok.SHA256, Size: 10},
		"userinfo":    {Name: "m.gguf", URL: "https://u:p@example.com/m.gguf", SHA256: ok.SHA256, Size: 10},
		"port":        {Name: "m.gguf", URL: "https://example.com:8443/m.gguf", SHA256: ok.SHA256, Size: 10},
		"hash":        {Name: "m.gguf", URL: ok.URL, SHA256: "ABC", Size: 10},
		"size":        {Name: "m.gguf", URL: ok.URL, SHA256: ok.SHA256, Size: 0},
		"upper hash":  {Name: "m.gguf", URL: ok.URL, SHA256: strings.Repeat("A", 64), Size: 10},
		"huge":        {Name: "m.gguf", URL: ok.URL, SHA256: ok.SHA256, Size: MaxSize + 1},
		"no log path": {},
	} {
		if err := f.Validate([]string{host}); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestExistingDifferentFileIsNotReplaced(t *testing.T) {
	r := newRig(t, serveFile)
	p := filepath.Join(r.dir, r.file.Name)
	if err := os.WriteFile(p, []byte("someone else's file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.fetch(); err == nil || !strings.Contains(err.Error(), "different contents") {
		t.Fatalf("err = %v", err)
	}
	if b, _ := os.ReadFile(p); string(b) != "someone else's file" {
		t.Fatal("existing file replaced")
	}
}

func TestHostAllowed(t *testing.T) {
	allow := []string{"huggingface.co", "*.hf.co"}
	for h, want := range map[string]bool{
		"huggingface.co": true, "us.aws.cdn.hf.co": true, "cdn-lfs.hf.co": true,
		"hf.co": false, "evilhf.co": false, "hf.co.evil.com": false, "huggingface.co.evil.com": false, "xhuggingface.co": false,
	} {
		if got := HostAllowed(allow, h); got != want {
			t.Errorf("%s: %v", h, got)
		}
	}
}

func TestFetchVerifyHook(t *testing.T) {
	r := newRig(t, serveFile)
	calls := 0
	r.opts.Verify = func(p string) error {
		calls++
		if !strings.HasSuffix(p, ".part") {
			return fmt.Errorf("verified %s, not the part file", p)
		}
		return errors.New("not a model")
	}
	if _, err := r.fetch(); err == nil || !strings.Contains(err.Error(), "not a model") {
		t.Fatalf("err = %v", err)
	}
	r.noFinal()
	if _, err := os.Stat(filepath.Join(r.dir, ".tiny.gguf.part")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("refused part file kept: %v", err)
	}
	// An existing, hash-correct file is checked too.
	r.opts.Verify = nil
	if _, err := r.fetch(); err != nil {
		t.Fatal(err)
	}
	r.opts.Verify = func(string) error { calls++; return errors.New("bad header") }
	if _, err := r.fetch(); err == nil || !strings.Contains(err.Error(), "bad header") || calls != 2 {
		t.Fatalf("existing: %v, calls %d", err, calls)
	}
}

func TestExtensions(t *testing.T) {
	r := newRig(t, func(r *rig) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(r.data) }
	})
	f := r.file
	f.Name = "image.tar.gz"
	if _, err := Fetch(context.Background(), f, r.dir, r.opts); err == nil {
		t.Fatal("a .tar.gz was fetched with the default extensions")
	}
	o := r.opts
	o.Extensions = []string{".tar.gz"}
	if _, err := Fetch(context.Background(), f, r.dir, o); err != nil {
		t.Fatal(err)
	}
	o.Extensions = []string{".tar.gz", ".PT"}
	f.Name = "evil.pt"
	if _, err := Fetch(context.Background(), f, r.dir, o); err == nil || !strings.Contains(err.Error(), "pickle") {
		t.Fatalf("pickle extension allowed: %v", err)
	}
}

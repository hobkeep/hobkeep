package models

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hobkeep/hobkeep/internal/catalog"
	"github.com/hobkeep/hobkeep/internal/download"
)

func testCatalog(t *testing.T, data []byte, acceptance bool) *catalog.Catalog {
	t.Helper()
	sum := sha256.Sum256(data)
	js := fmt.Sprintf(`{"schema":1,"sources":[{"id":"hf","base":"https://example.com","hosts":["example.com"]}],
"models":[{"id":"tiny","name":"Tiny","tasks":["chat"],"licence":{"id":"custom","url":"https://example.com/licence","requires_acceptance":%v},
"files":[{"name":"tiny.gguf","source":"hf","repo":"org/repo","revision":"0123456789abcdef0123456789abcdef01234567","path":"tiny.gguf","sha256":"%s","size":%d}]}]}`,
		acceptance, hex.EncodeToString(sum[:]), len(data))
	c, err := catalog.Parse([]byte(js))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func testClient(t *testing.T, data []byte) download.Options {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(data) }))
	t.Cleanup(srv.Close)
	c := srv.Client()
	tr := c.Transport.(*http.Transport).Clone()
	tr.DialContext = func(ctx context.Context, n, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, n, srv.Listener.Addr().String())
	}
	c.Transport = tr
	return download.Options{Client: c}
}

func TestPull(t *testing.T) {
	data := []byte(strings.Repeat("gguf", 5000))
	root := filepath.Join(t.TempDir(), "hk")
	cat := testCatalog(t, data, true)

	_, err := Pull(context.Background(), root, cat, "tiny", PullOptions{Client: testClient(t, data)})
	if !errors.Is(err, ErrLicence) {
		t.Fatalf("licence gate: %v", err)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatal("refused pull touched the disk")
	}
	var lines []string
	res, err := Pull(context.Background(), root, cat, "tiny", PullOptions{
		AcceptLicence: true, Client: testClient(t, data), Progress: func(s string) { lines = append(lines, s) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "models", "tiny.gguf")); string(b) != string(data) {
		t.Fatal("model not installed")
	}
	var rec Record
	b, _ := os.ReadFile(res.Record)
	if err := json.Unmarshal(b, &rec); err != nil || !rec.LicenceAccepted || len(rec.Files) != 1 || rec.Files[0].SHA256 == "" {
		t.Fatalf("record %s %v", b, err)
	}
	if len(lines) < 2 || !strings.Contains(strings.Join(lines, "\n"), "verified") {
		t.Fatalf("progress %q", lines)
	}
	if _, err := Pull(context.Background(), root, cat, "nope", PullOptions{}); err == nil {
		t.Fatal("unknown model pulled")
	}
}

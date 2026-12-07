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
	"github.com/hobkeep/hobkeep/internal/gguf/gguftest"
)

const tmpl = "{{ messages }}"

func hexSum(s []byte) string {
	sum := sha256.Sum256(s)
	return hex.EncodeToString(sum[:])
}

func testCatalog(t *testing.T, data []byte, acceptance bool) *catalog.Catalog {
	t.Helper()
	return pinnedCatalog(t, data, acceptance, `{"tokenizer.chat_template":"`+hexSum([]byte(tmpl))+`"}`)
}

func pinnedCatalog(t *testing.T, data []byte, acceptance bool, pins string) *catalog.Catalog {
	t.Helper()
	js := fmt.Sprintf(`{"schema":1,"published":"2026-12-01","sources":[{"id":"hf","base":"https://example.com","hosts":["example.com"]}],
"models":[{"id":"tiny","name":"Tiny","tasks":["chat"],"licence":{"id":"custom","url":"https://example.com/licence","requires_acceptance":%v},
"files":[{"name":"tiny.gguf","source":"hf","repo":"org/repo","revision":"0123456789abcdef0123456789abcdef01234567","path":"tiny.gguf","sha256":"%s","size":%d,"chat_templates":%s}]}]}`,
		acceptance, hexSum(data), len(data), pins)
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
	data := gguftest.File(map[string]string{"general.architecture": "llama", "tokenizer.chat_template": tmpl}, 5000)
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
	if err := json.Unmarshal(b, &rec); err != nil || !rec.LicenceAccepted || len(rec.Files) != 1 || rec.Files[0].SHA256 == "" || rec.Files[0].ChatTemplates["tokenizer.chat_template"] != tmpl {
		t.Fatalf("record %s %v", b, err)
	}
	if len(lines) < 2 || !strings.Contains(strings.Join(lines, "\n"), "verified") {
		t.Fatalf("progress %q", lines)
	}
	if _, err := Pull(context.Background(), root, cat, "nope", PullOptions{}); err == nil {
		t.Fatal("unknown model pulled")
	}
}

func TestPullRefusesUnpinnedOrInvalid(t *testing.T) {
	good := gguftest.File(map[string]string{"tokenizer.chat_template": tmpl}, 64)
	for name, tc := range map[string]struct {
		data []byte
		pins string
		want string
	}{
		"not gguf":          {[]byte(strings.Repeat("x", 4000)), `{}`, "not a GGUF file"},
		"template changed":  {gguftest.File(map[string]string{"tokenizer.chat_template": tmpl + "{{ system }}"}, 64), `{"tokenizer.chat_template":"` + hexSum([]byte(tmpl)) + `"}`, "the catalog pins"},
		"extra template":    {gguftest.File(map[string]string{"tokenizer.chat_template": tmpl, "tokenizer.chat_template.rag": "x"}, 64), `{"tokenizer.chat_template":"` + hexSum([]byte(tmpl)) + `"}`, "does not pin"},
		"missing template":  {gguftest.File(nil, 64), `{"tokenizer.chat_template":"` + hexSum([]byte(tmpl)) + `"}`, "missing"},
		"unpinned template": {good, `{}`, "does not pin"},
	} {
		root := filepath.Join(t.TempDir(), "hk")
		cat := pinnedCatalog(t, tc.data, false, tc.pins)
		_, err := Pull(context.Background(), root, cat, "tiny", PullOptions{Client: testClient(t, tc.data)})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
		if ents, _ := os.ReadDir(filepath.Join(root, "models")); len(ents) != 0 {
			t.Errorf("%s: left %v in the models folder", name, ents)
		}
	}
}

func TestCheckFile(t *testing.T) {
	data := gguftest.File(map[string]string{"tokenizer.chat_template": "line one\nline two"}, 64)
	root := filepath.Join(t.TempDir(), "hk")
	cat := pinnedCatalog(t, data, false, `{"tokenizer.chat_template":"`+hexSum([]byte("line one\nline two"))+`"}`)
	if _, err := Pull(context.Background(), root, cat, "tiny", PullOptions{Client: testClient(t, data)}); err != nil {
		t.Fatal(err)
	}
	in, err := LoadInstalled(root)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "models")
	if err := in.CheckFile(dir, "tiny.gguf"); err != nil {
		t.Fatal(err)
	}
	// Same size, different template: the attack the pin is for.
	evil := gguftest.File(map[string]string{"tokenizer.chat_template": "line one\nline TWO"}, 64)
	if err := os.WriteFile(filepath.Join(dir, "tiny.gguf"), evil, 0o600); err != nil {
		t.Fatal(err)
	}
	err = in.CheckFile(dir, "tiny.gguf")
	if err == nil || !strings.Contains(err.Error(), "changed since install") || !strings.Contains(err.Error(), "line 2") || !strings.Contains(err.Error(), "line TWO") {
		t.Fatalf("err = %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "mine.gguf"), gguftest.File(nil, 8), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := in.CheckFile(dir, "mine.gguf"); !errors.Is(err, ErrNotFromCatalog) {
		t.Fatalf("hand-placed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "junk.gguf"), []byte("GGUFjunk"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := in.CheckFile(dir, "junk.gguf"); err == nil || errors.Is(err, ErrNotFromCatalog) {
		t.Fatalf("junk: %v", err)
	}
}

func TestPullRefusesWithoutSpace(t *testing.T) {
	var lines []string
	say := func(f string, a ...any) { lines = append(lines, fmt.Sprintf(f, a...)) }
	dir := t.TempDir()
	err := checkSpace(dir, []catalog.File{{Name: "huge.gguf", Size: 1 << 62}}, say)
	if !errors.Is(err, ErrNoSpace) || !strings.Contains(err.Error(), "only") {
		t.Fatalf("huge: %v", err)
	}
	if err := checkSpace(dir, []catalog.File{{Name: "tiny.gguf", Size: 1000}}, say); err != nil {
		t.Fatal(err)
	}
	if len(lines) == 0 || !strings.Contains(lines[0], "1.0 KB to download") {
		t.Fatalf("lines %q", lines)
	}
}

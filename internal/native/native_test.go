//go:build !windows

package native

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hobkeep/hobkeep/internal/download"
)

type entry struct {
	name, link string
	typ        byte
	body       string
	mode       int64
}

func archive(t *testing.T, es ...entry) string {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range es {
		h := &tar.Header{Name: e.name, Linkname: e.link, Typeflag: e.typ, Mode: e.mode, Size: int64(len(e.body))}
		if e.typ != tar.TypeReg {
			h.Size = 0
		}
		if h.Mode == 0 {
			h.Mode = 0o644
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if e.typ == tar.TypeReg {
			_, _ = tw.Write([]byte(e.body))
		}
	}
	_ = tw.Close()
	_ = gz.Close()
	p := filepath.Join(t.TempDir(), "a.tar.gz")
	if err := os.WriteFile(p, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestExtract(t *testing.T) {
	good := archive(t,
		entry{name: "d/", typ: tar.TypeDir},
		entry{name: "d/llama-server", typ: tar.TypeReg, body: "bin", mode: 0o755},
		entry{name: "d/libggml.1.dylib", typ: tar.TypeReg, body: "lib"},
		entry{name: "d/libggml.dylib", typ: tar.TypeSymlink, link: "libggml.1.dylib"},
	)
	dir := filepath.Join(t.TempDir(), "out")
	if err := extract(good, dir); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(dir, "d", "llama-server"))
	if err != nil || fi.Mode().Perm() != 0o500 {
		t.Errorf("program: %v %v", fi.Mode(), err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "d", "libggml.dylib")); err != nil || string(b) != "lib" {
		t.Errorf("link: %q %v", b, err)
	}

	for name, es := range map[string][]entry{
		"dot dot":         {{name: "../x", typ: tar.TypeReg, body: "x"}},
		"absolute":        {{name: "/tmp/x", typ: tar.TypeReg, body: "x"}},
		"link out":        {{name: "l", typ: tar.TypeSymlink, link: "../../etc"}},
		"absolute link":   {{name: "l", typ: tar.TypeSymlink, link: "/etc/passwd"}},
		"hard link":       {{name: "h", typ: tar.TypeLink, link: "x"}},
		"device":          {{name: "c", typ: tar.TypeChar}},
		"through a link":  {{name: "l", typ: tar.TypeSymlink, link: "."}, {name: "l/../../x", typ: tar.TypeReg, body: "x"}},
		"over a link":     {{name: "f", typ: tar.TypeReg, body: "a"}, {name: "l", typ: tar.TypeSymlink, link: "f"}, {name: "l", typ: tar.TypeReg, body: "b"}},
		"control chars":   {{name: "a\nb", typ: tar.TypeReg, body: "x"}},
		"windows slashes": {{name: "a\\..\\..\\x", typ: tar.TypeReg, body: "x"}},
	} {
		out := filepath.Join(t.TempDir(), "out")
		if err := extract(archive(t, es...), out); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if _, err := os.Lstat(out); err == nil {
			t.Errorf("%s: left a folder", name)
		}
	}
}

func TestProfileRefusesOddPaths(t *testing.T) {
	ok := Paths{Programs: []string{"/a/Application Support/b"}, Models: "/m", Config: "/c.yaml", Cache: "/c", Temp: "/t"}
	if p, err := Profile(ok); err != nil || !strings.Contains(p, `(subpath "/a/Application Support/b")`) {
		t.Fatalf("%v\n%s", err, p)
	}
	for _, bad := range []string{`/a"b`, `/a\b`, "/a\nb", "relative"} {
		p := ok
		p.Models = bad
		if _, err := Profile(p); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestConfig(t *testing.T) {
	b, err := Config("/a b/llama-server", "/m m", []Model{{Name: "qwen", File: "q.gguf", Context: 4096, Flags: []string{"-ngl", "99"}}})
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, want := range []string{`\"/a b/llama-server\" --host 127.0.0.1`, `--model \"/m m/q.gguf\"`, "-ngl 99", `"proxy": "http://127.0.0.1:${PORT}"`, "${env.HOBKEEP_UPSTREAM_KEY}"} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in\n%s", want, s)
		}
	}
	for _, m := range []Model{
		{Name: "x", File: "../x.gguf", Context: 1},
		{Name: "x y", File: "x.gguf", Context: 1},
		{Name: "x", File: "x.gguf", Context: 1, Flags: []string{"--a; rm"}},
		{Name: "x", File: "x.gguf", Context: 1, Flags: []string{"$(id)"}},
	} {
		if _, err := Config("/s", "/m", []Model{m}); err == nil {
			t.Errorf("%+v accepted", m)
		}
	}
	if _, err := Config("/s`x`", "/m", nil); err == nil {
		t.Error("odd server path accepted")
	}
}

func TestJudge(t *testing.T) {
	good := []Check{{Name: "internet"}, {Name: "internet-v6"}, {Name: "names"}, {Name: "secret"}, {Name: "loopback", Reached: true}}
	if err := Judge(good); err != nil {
		t.Fatal(err)
	}
	for i := range good {
		bad := append([]Check(nil), good...)
		bad[i].Reached = !bad[i].Reached
		if Judge(bad) == nil {
			t.Errorf("%s flipped: accepted", bad[i].Name)
		}
	}
	if Judge(good[1:]) == nil {
		t.Error("a missing check was accepted")
	}
}

func TestPinsAreValid(t *testing.T) {
	for _, p := range darwinArm64 {
		f := p.file()
		if err := f.Validate(ReleaseHosts); err == nil {
			t.Errorf("%s: .tar.gz passed the model check", p.Name) // only allowed with Extensions
		}
		if !strings.HasSuffix(f.URL, "/"+p.File) || len(p.SHA256) != 64 || p.Size <= 0 {
			t.Errorf("%+v", p)
		}
	}
	_ = download.File{}
}

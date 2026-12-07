package catalog

import (
	"strings"
	"testing"
)

func TestEmbedded(t *testing.T) {
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	m, ok := c.Model("stories15m-q4_0")
	if !ok || m.Size() != 19077344 {
		t.Fatalf("%+v", m)
	}
	src, _ := c.Source("huggingface")
	f := c.Download(src, m.Files[0])
	if f.URL != "https://huggingface.co/ggml-org/models/resolve/499bc8821c6b12b4e53c5bffcb21ec206f212d81/tinyllamas/stories15M-q4_0.gguf" {
		t.Fatal(f.URL)
	}
}

func TestRejects(t *testing.T) {
	base := string(embedded)
	for name, edit := range map[string][2]string{
		"branch revision": {`"revision": "499bc8821c6b12b4e53c5bffcb21ec206f212d81"`, `"revision": "main"`},
		"http base":       {`"base": "https://huggingface.co"`, `"base": "http://huggingface.co"`},
		"base with path":  {`"base": "https://huggingface.co"`, `"base": "https://huggingface.co/x"`},
		"base off-list":   {`"hosts": ["huggingface.co", "*.hf.co"]`, `"hosts": ["*.hf.co"]`},
		"broad wildcard":  {`"*.hf.co"`, `"*.co"`},
		"traversal":       {`"path": "tinyllamas/stories15M-q4_0.gguf"`, `"path": "../x/stories15M-q4_0.gguf"`},
		"pickle":          {`"name": "stories15M-q4_0.gguf"`, `"name": "stories15M.bin"`},
		"unknown field":   {`"schema": 1,`, `"schema": 1, "extra": true,`},
		"schema":          {`"schema": 1,`, `"schema": 2,`},
		"bad hash":        {`"sha256": "66967f`, `"sha256": "XX967f`},
		"unknown source":  {`"source": "huggingface"`, `"source": "elsewhere"`},
		"no licence":      {`"id": "MIT"`, `"id": ""`},
	} {
		b := strings.Replace(base, edit[0], edit[1], 1)
		if b == base {
			t.Fatalf("%s: edit did not apply", name)
		}
		if _, err := Parse([]byte(b)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

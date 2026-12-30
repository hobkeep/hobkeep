package models

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/hobkeep/hobkeep/internal/gguf"
	"github.com/hobkeep/hobkeep/internal/home"
)

// Installed is what the records say about the files in the models folder.
type Installed map[string]RecordFile // by file name

// LoadInstalled reads every model record under the hobkeep directory.
func LoadInstalled(root string) (Installed, error) {
	dir := filepath.Join(home.At(root).State, "models")
	ents, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return Installed{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := Installed{}
	for _, e := range ents {
		if !e.Type().IsRegular() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name())) // #nosec G304 -- our own state dir
		if err != nil {
			return nil, err
		}
		var rec Record
		if err := json.Unmarshal(b, &rec); err != nil {
			return nil, fmt.Errorf("model record %s: %w", e.Name(), err)
		}
		for _, f := range rec.Files {
			out[f.Name] = f
		}
	}
	return out, nil
}

// ErrNotFromCatalog means a file has no install record: it was put in the
// models folder by hand. Its structure was still checked.
var ErrNotFromCatalog = errors.New("not installed from the catalog")

// CheckFile checks a model file before the runtime loads it: its GGUF
// structure always; for a catalog install, also its size and that its
// chat templates are the ones verified at install. A template mismatch is
// reported with the first line that differs.
func (in Installed) CheckFile(dir, name string) error {
	p := filepath.Join(dir, name)
	info, err := gguf.CheckFile(p, gguf.Limits{})
	if err != nil {
		return err
	}
	rec, ok := in[name]
	if !ok {
		return ErrNotFromCatalog
	}
	if fi, err := os.Stat(p); err != nil || fi.Size() != rec.Size {
		return fmt.Errorf("size changed since install (record: %d bytes)", rec.Size)
	}
	keys := map[string]bool{}
	for k := range info.TemplateText {
		keys[k] = true
	}
	for k := range rec.ChatTemplates {
		keys[k] = true
	}
	sorted := make([]string, 0, len(keys))
	for k := range keys {
		sorted = append(sorted, k)
	}
	slices.Sort(sorted)
	for _, k := range sorted {
		want, had := rec.ChatTemplates[k]
		got, has := info.TemplateText[k]
		switch {
		case !had:
			return fmt.Errorf("chat template %s appeared after install", k)
		case !has:
			return fmt.Errorf("chat template %s is gone since install", k)
		case got != want:
			return fmt.Errorf("chat template %s changed since install (sha256 %s, was %s)%s", k, short(got), short(want), firstDiff(want, got))
		}
	}
	return nil
}

// CanThink reports whether a model's chat template has the switch for
// reasoning that Qwen introduced and others copied. A model that always
// reasons has none, so it is false for those.
func (in Installed) CanThink(dir, name string) bool {
	t := in[name].ChatTemplates
	if _, ok := in[name]; !ok {
		info, err := gguf.CheckFile(filepath.Join(dir, name), gguf.Limits{})
		if err != nil {
			return false
		}
		t = info.TemplateText
	}
	// The named variants are for tools, which the chat page does not use.
	return strings.Contains(t["tokenizer.chat_template"], "enable_thinking")
}

func short(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:16]
}

// firstDiff shows the first line where two texts differ.
func firstDiff(a, b string) string {
	al, bl := strings.Split(a, "\n"), strings.Split(b, "\n")
	for i := 0; i < max(len(al), len(bl)); i++ {
		var x, y string
		if i < len(al) {
			x = al[i]
		}
		if i < len(bl) {
			y = bl[i]
		}
		if x != y {
			return fmt.Sprintf(":\n  line %d\n  - %.200q\n  + %.200q", i+1, x, y)
		}
	}
	return ""
}

// Package models installs catalog models into the hobkeep directory: the
// licence gate, the verified download of each file, and a record of what
// was installed, from where, under which licence.
package models

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/hobkeep/hobkeep/internal/catalog"
	"github.com/hobkeep/hobkeep/internal/download"
	"github.com/hobkeep/hobkeep/internal/egress"
	"github.com/hobkeep/hobkeep/internal/gguf"
	"github.com/hobkeep/hobkeep/internal/home"
	"github.com/hobkeep/hobkeep/internal/install"
	"github.com/hobkeep/hobkeep/internal/manifest"
)

// ErrLicence means the model's licence must be accepted first.
var ErrLicence = errors.New("licence not accepted")

// PullOptions configure Pull.
type PullOptions struct {
	// AcceptLicence records the person's acceptance of a licence that
	// requires it.
	AcceptLicence bool
	// Progress receives human-readable progress lines.
	Progress func(string)
	// Client overrides the HTTP client (tests).
	Client download.Options
}

// Record is what Pull writes for an installed model.
type Record struct {
	Model           string          `json:"model"`
	Licence         catalog.Licence `json:"licence"`
	LicenceAccepted bool            `json:"licence_accepted"`
	Files           []RecordFile    `json:"files"`
	Installed       time.Time       `json:"installed"`
}

// RecordFile is one verified file.
type RecordFile struct {
	Name   string `json:"name"`
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	// ChatTemplates holds the verified text of each chat template, by
	// metadata key, so a later change can be shown as a diff.
	ChatTemplates map[string]string `json:"chat_templates,omitempty"`
}

// Result of Pull.
type Result struct {
	Model  string   `json:"model"`
	Files  []string `json:"files"`
	Bytes  int64    `json:"bytes"` // transferred now
	Record string   `json:"record"`
}

// Pull downloads every file of model id into the models folder of the
// hobkeep directory at root.
func Pull(ctx context.Context, root string, cat *catalog.Catalog, id string, o PullOptions) (*Result, error) {
	say := func(format string, a ...any) {
		if o.Progress != nil {
			o.Progress(fmt.Sprintf(format, a...))
		}
	}
	m, ok := cat.Model(id)
	if !ok {
		return nil, fmt.Errorf("no model %q in the catalog", id)
	}
	if m.Licence.RequiresAcceptance && !o.AcceptLicence {
		return nil, fmt.Errorf("%w: %s is under %s (%s), which must be accepted before download", ErrLicence, m.Name, m.Licence.ID, m.Licence.URL)
	}
	l, man, err := install.PrepareHome(root)
	if err != nil {
		return nil, err
	}
	defer man.Close()
	for _, d := range []string{l.EgressLogs(), filepath.Join(l.State, "models")} {
		if err := ensureDir(man, d); err != nil {
			return nil, err
		}
	}
	log, err := egress.OpenLog(l.EgressLogs(), egress.SourceDownloader)
	if err != nil {
		return nil, err
	}
	defer log.Close()

	say("%s: %s, licence %s, %d file(s), %s", m.ID, m.Name, m.Licence.ID, len(m.Files), human(m.Size()))
	res := &Result{Model: m.ID}
	rec := Record{Model: m.ID, Licence: m.Licence, LicenceAccepted: o.AcceptLicence || !m.Licence.RequiresAcceptance}
	for _, cf := range m.Files {
		src, _ := cat.Source(cf.Source)
		f := cat.Download(src, cf)
		dopts := o.Client
		dopts.Allow = src.Hosts
		dopts.Log = log
		// Structure and chat templates are checked before the file is
		// renamed into place, and for a file already there.
		var verified *gguf.Info
		dopts.Verify = func(p string) error {
			info, err := gguf.CheckFile(p, gguf.Limits{})
			if err != nil {
				return err
			}
			if err := matchTemplates(cf.ChatTemplates, info); err != nil {
				return err
			}
			verified = info
			return nil
		}
		last := -1
		dopts.Progress = func(done, total int64) {
			pct := int(done * 100 / total)
			if pct/10 != last/10 {
				last = pct
				say("  %s %3d%% (%s of %s)", f.Name, pct, human(done), human(total))
			}
		}
		r, err := download.Fetch(ctx, f, l.Models, dopts)
		if err != nil {
			return res, err
		}
		if r.Already {
			say("  %s already installed and verified", f.Name)
		} else {
			say("  %s verified (sha256 %s)", f.Name, f.SHA256[:16]+"…")
		}
		say("  %s: GGUF v%d, %d tensors, %s, %d chat template(s) as pinned", f.Name, verified.Version, verified.Tensors, verified.Architecture, len(verified.Templates))
		res.Files = append(res.Files, f.Name)
		res.Bytes += r.Bytes
		rec.Files = append(rec.Files, RecordFile{Name: f.Name, URL: f.URL, SHA256: f.SHA256, Size: f.Size, ChatTemplates: verified.TemplateText})
	}
	rec.Installed = time.Now().UTC()
	p := filepath.Join(l.State, "models", m.ID+".json")
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return res, err
	}
	if err := os.WriteFile(p, append(b, '\n'), 0o600); err != nil {
		return res, err
	}
	res.Record = p
	return res, nil
}

func ensureDir(m *manifest.Manifest, dir string) error {
	if m.Has(manifest.KindDir, dir) {
		return home.CheckPrivate(dir)
	}
	return m.Record(manifest.KindDir, dir, map[string]string{manifest.AttrClass: manifest.ClassData}, func() error {
		if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
		return home.CheckPrivate(dir)
	})
}

func human(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

// matchTemplates requires the file's chat templates to be exactly the
// pinned ones.
func matchTemplates(pins map[string]string, info *gguf.Info) error {
	for k, want := range pins {
		got, ok := info.Templates[k]
		if !ok {
			return fmt.Errorf("chat template %s is pinned but missing from the file", k)
		}
		if got != want {
			return fmt.Errorf("chat template %s has sha256 %s, the catalog pins %s", k, got, want)
		}
	}
	for k := range info.Templates {
		if _, ok := pins[k]; !ok {
			return fmt.Errorf("the file carries chat template %s, which the catalog does not pin", k)
		}
	}
	return nil
}

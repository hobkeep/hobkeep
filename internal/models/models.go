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
	"github.com/hobkeep/hobkeep/internal/storage"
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
	if err := checkSpace(l.Models, m.Files, say); err != nil {
		return nil, err
	}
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

func human(n int64) string { return storage.Bytes(uint64(max(n, 0))) }

// ErrNoSpace means a download would not fit on the models drive.
var ErrNoSpace = errors.New("not enough disk space")

// checkSpace shows what the download costs on the models drive and refuses
// one that would leave less than the safety margin free.
func checkSpace(dir string, files []catalog.File, say func(string, ...any)) error {
	need := storage.Need(dir, files)
	if need == 0 {
		return nil
	}
	v, err := storage.VolumeOf(dir)
	if err != nil {
		return err
	}
	e := storage.EstimateFor(v, need)
	if !e.Fits {
		return fmt.Errorf("%w on the drive holding %s: %s", ErrNoSpace, dir, e.Reason)
	}
	say("  disk: %s to download to %s; %s free now, %s after (%.0f%% of %s used)",
		storage.Bytes(need), dir, storage.Bytes(v.Free), storage.Bytes(e.FreeAfter), e.UsedAfter*100, storage.Bytes(v.Total))
	if e.Warn {
		say("  warning: the drive will be over %.0f%% full; hobkeep storage set-models-dir can move models to another drive", storage.WarnAbove*100)
	}
	return nil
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

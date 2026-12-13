package models

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/hobkeep/hobkeep/internal/home"
	"github.com/hobkeep/hobkeep/internal/storage"
)

// VerifyStatus is what Verify found out about one file.
type VerifyStatus string

// The results of a check. The records are in the hobkeep directory, not in
// the models folder, so a change on a removable drive cannot also change
// what the file is compared with.
const (
	VerifyOK      VerifyStatus = "ok"      // same bytes as at install
	VerifyChanged VerifyStatus = "changed" // not the bytes that were installed
	VerifyMissing VerifyStatus = "missing" // installed, but gone
	VerifyUnknown VerifyStatus = "unknown" // put there by hand: nothing to compare with
)

// VerifiedFile is the result for one file in the models folder.
type VerifiedFile struct {
	Name   string       `json:"name"`
	Status VerifyStatus `json:"status"`
	SHA256 string       `json:"sha256,omitempty"` // as found
	Detail string       `json:"detail,omitempty"`
}

// Verify re-hashes every model file and compares it with the SHA-256 it was
// installed with. An error means the check did not finish.
func Verify(ctx context.Context, root string, progress func(string)) ([]VerifiedFile, error) {
	dir, err := storage.ModelsDir(root)
	if err != nil {
		return nil, err
	}
	if dir != home.At(root).Models {
		id, err := home.ReadInstallID(root)
		if err != nil {
			return nil, err
		}
		if err := storage.CheckModelsDir(dir, id); err != nil {
			return nil, err
		}
	}
	recs, err := LoadInstalled(root)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(recs))
	for n := range recs {
		names = append(names, n)
	}
	ents, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	for _, e := range ents {
		if _, ok := recs[e.Name()]; !ok && strings.HasSuffix(e.Name(), ".gguf") {
			names = append(names, e.Name())
		}
	}
	slices.Sort(names)
	out := make([]VerifiedFile, 0, len(names))
	for _, n := range names {
		rec, known := recs[n]
		v, err := verifyFile(ctx, filepath.Join(dir, n), rec, known, progress)
		if err != nil {
			return out, err
		}
		v.Name = n
		out = append(out, v)
	}
	return out, nil
}

func verifyFile(ctx context.Context, p string, rec RecordFile, known bool, progress func(string)) (VerifiedFile, error) {
	fi, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return VerifiedFile{Status: VerifyMissing}, nil
	}
	if err != nil {
		return VerifiedFile{}, err
	}
	if !fi.Mode().IsRegular() {
		return VerifiedFile{Status: VerifyChanged, Detail: "not a regular file"}, nil
	}
	if known && fi.Size() != rec.Size {
		return VerifiedFile{Status: VerifyChanged, Detail: fmt.Sprintf("%d bytes, %d at install", fi.Size(), rec.Size)}, nil
	}
	if progress != nil {
		progress(fmt.Sprintf("Reading %s (%s)...", filepath.Base(p), human(fi.Size())))
	}
	f, err := os.Open(p) // #nosec G304 -- a file name listed in the models folder or our own record
	if err != nil {
		return VerifiedFile{}, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, readerCtx{ctx, f}); err != nil {
		return VerifiedFile{}, fmt.Errorf("%s: %w", filepath.Base(p), err)
	}
	v := VerifiedFile{Status: VerifyOK, SHA256: hex.EncodeToString(h.Sum(nil))}
	switch {
	case !known:
		v.Status, v.Detail = VerifyUnknown, ErrNotFromCatalog.Error()
	case v.SHA256 != rec.SHA256:
		v.Status, v.Detail = VerifyChanged, "SHA-256 "+rec.SHA256+" at install"
	}
	return v, nil
}

// readerCtx stops a long read when its context ends.
type readerCtx struct {
	ctx context.Context
	r   io.Reader
}

func (r readerCtx) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

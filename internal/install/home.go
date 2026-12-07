// Package install prepares the machine for hobkeep. Every change goes
// through the install manifest so `hobkeep uninstall` can reverse it.
package install

import (
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/hobkeep/hobkeep/internal/home"
	"github.com/hobkeep/hobkeep/internal/manifest"
	"github.com/hobkeep/hobkeep/internal/storage"
)

// PrepareHome creates (or validates) the hobkeep directory at root, opens
// its manifest and records every directory it creates. It is idempotent:
// running it again on a prepared directory changes nothing.
func PrepareHome(root string) (home.Layout, *manifest.Manifest, error) {
	l := home.At(root)
	created := false
	switch fi, err := os.Lstat(root); {
	case errors.Is(err, fs.ErrNotExist):
		if err := os.Mkdir(root, 0o700); err != nil {
			return l, nil, err
		}
		created = true
	case err != nil:
		return l, nil, err
	case !fi.IsDir() || fi.Mode()&fs.ModeSymlink != 0:
		return l, nil, fmt.Errorf("%s exists and is not a directory", root)
	}
	if err := home.CheckPrivate(root); err != nil {
		return l, nil, err
	}

	id, err := home.ReadInstallID(root)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if !created {
			if empty, _ := isEmpty(root); !empty {
				return l, nil, fmt.Errorf("%s already exists, is not empty and was not created by hobkeep", root)
			}
		}
		if id, err = home.NewInstallID(); err != nil {
			return l, nil, err
		}
		if err := home.WriteMarker(root, id); err != nil {
			return l, nil, err
		}
	case err != nil:
		return l, nil, err
	}
	l.InstallID = id

	m, err := manifest.Open(l.Manifest)
	if err != nil {
		return l, nil, err
	}
	if !m.Has(manifest.KindHome, root) {
		// The directory had to exist before its manifest could; record it
		// first so it is reversed last.
		if err := m.Record(manifest.KindHome, root, map[string]string{"install_id": id}, func() error { return nil }); err != nil {
			return l, m, err
		}
	}
	classes := map[string]string{l.Config: manifest.ClassData, l.State: manifest.ClassData, l.Models: manifest.ClassModels}
	for _, dir := range l.Subdirs() {
		if m.Has(manifest.KindDir, dir) {
			continue
		}
		attrs := map[string]string{}
		if c := classes[dir]; c != "" {
			attrs[manifest.AttrClass] = c
		}
		err := m.Record(manifest.KindDir, dir, attrs, func() error {
			if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
				return err
			}
			return home.CheckPrivate(dir)
		})
		if err != nil {
			return l, m, err
		}
	}
	// A models folder elsewhere (another drive) replaces the default one,
	// which stays as an empty folder.
	dir, err := storage.ModelsDir(root)
	if err != nil {
		return l, m, err
	}
	if dir != l.Models {
		if err := storage.CheckModelsDir(dir, id); err != nil {
			return l, m, err
		}
		l.Models = dir
	}
	return l, m, nil
}

func isEmpty(dir string) (bool, error) {
	entries, err := os.ReadDir(dir)
	return len(entries) == 0, err
}

// SetModelsDir makes dir the models folder of the hobkeep directory at
// root (see storage.SetModelsDir). It works when the current folder is
// unusable, such as on a drive that is gone.
func SetModelsDir(root, dir string) (string, error) {
	l, m, err := PrepareHome(root)
	if m != nil {
		defer m.Close()
	}
	if err != nil && (m == nil || !errors.Is(err, storage.ErrModelsDir)) {
		return "", err
	}
	return storage.SetModelsDir(root, m, l.InstallID, dir)
}

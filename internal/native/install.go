package native

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/hobkeep/hobkeep/internal/download"
)

// Install makes sure each pin is unpacked under dir, downloading and
// checking what is missing. An unpacked folder is named after the archive's
// hash, so a new pin never reuses an old folder. It returns the programs'
// folders, by pin name.
func Install(ctx context.Context, dir string, pins []Pin, o download.Options) (map[string]string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	dl := filepath.Join(dir, "downloads")
	if err := os.MkdirAll(dl, 0o700); err != nil {
		return nil, err
	}
	o.Extensions = []string{".tar.gz"}
	if o.Allow == nil {
		o.Allow = ReleaseHosts
	}
	out := map[string]string{}
	for _, p := range pins {
		target := filepath.Join(dir, p.Name+"-"+p.SHA256[:16])
		out[p.Name] = target
		if fi, err := os.Lstat(filepath.Join(target, filepath.FromSlash(p.Exec))); err == nil && fi.Mode().IsRegular() {
			continue
		}
		if _, err := os.Lstat(target); err == nil {
			// Unpacking was interrupted.
			if err := os.RemoveAll(target); err != nil {
				return nil, err
			}
		}
		r, err := download.Fetch(ctx, p.file(), dl, o)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", p.Name, err)
		}
		tmp := target + ".unpacking"
		_ = os.RemoveAll(tmp)
		if err := extract(r.Path, tmp); err != nil {
			return nil, fmt.Errorf("%s: %w", p.File, err)
		}
		if fi, err := os.Lstat(filepath.Join(tmp, filepath.FromSlash(p.Exec))); err != nil || !fi.Mode().IsRegular() || fi.Mode()&0o100 == 0 {
			_ = os.RemoveAll(tmp)
			return nil, fmt.Errorf("%s: no program %s in the archive", p.File, p.Exec)
		}
		if err := os.Rename(tmp, target); err != nil {
			return nil, err
		}
		_ = os.Remove(r.Path)
	}
	return out, prune(dir, out)
}

// prune removes unpacked folders of pins no longer in use.
func prune(dir string, keep map[string]string) error {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	used := map[string]bool{}
	for _, v := range keep {
		used[filepath.Base(v)] = true
	}
	for _, e := range ents {
		n := e.Name()
		if !e.IsDir() || n == "downloads" || used[n] || !strings.Contains(n, "-") {
			continue
		}
		if err := makeWritable(filepath.Join(dir, n)); err != nil {
			return err
		}
		if err := os.RemoveAll(filepath.Join(dir, n)); err != nil {
			return err
		}
	}
	return nil
}

// makeWritable undoes extract's read-only modes so a folder can be deleted.
// It works inside an os.Root, so a link cannot point it elsewhere.
func makeWritable(dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	return fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			return root.Chmod(p, 0o700)
		}
		return root.Chmod(p, 0o600)
	})
}

// Remove deletes everything Install made under dir.
func Remove(dir string) error {
	if err := makeWritable(dir); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return os.RemoveAll(dir)
}

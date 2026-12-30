package native

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// maxUnpacked caps what one archive may unpack to.
const maxUnpacked = 1 << 30

// extract unpacks a .tar.gz into dir, which must not exist yet. It takes
// regular files, directories and symlinks that stay inside dir, and refuses
// everything else: absolute or ".." paths, links out, hard links, devices.
// Files end up read-only.
func extract(archive, dir string) (err error) {
	f, err := os.Open(archive) // #nosec G304 -- an archive the downloader verified
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(dir)
		}
	}()
	// Every write goes through root: the kernel refuses a path, links
	// included, that resolves outside dir. The checks below say why.
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	tr := tar.NewReader(gz)
	var total int64
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		name, err := cleanName(h.Name)
		if err != nil {
			return err
		}
		if name == "." {
			continue
		}
		target := filepath.FromSlash(name)
		if parent := filepath.Dir(target); parent != "." {
			if err := root.MkdirAll(parent, 0o700); err != nil {
				return err
			}
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err := root.Mkdir(target, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
				return err
			}
		case tar.TypeReg:
			total += h.Size
			if h.Size < 0 || total > maxUnpacked {
				return errors.New("archive too large")
			}
			if err := writeFile(root, target, tr, h.Size, h.FileInfo().Mode()&0o111 != 0); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if path.IsAbs(h.Linkname) {
				return fmt.Errorf("%s: link to an absolute path", name)
			}
			if _, err := cleanName(path.Join(path.Dir(name), h.Linkname)); err != nil { // #nosec G305 -- this is the check
				return fmt.Errorf("%s: link out of the archive", name)
			}
			if err := root.Symlink(h.Linkname, target); err != nil {
				return err
			}
		default:
			return fmt.Errorf("%s: unsupported entry type %q", name, h.Typeflag)
		}
	}
	return nil
}

// cleanName returns a slash-separated relative path inside the archive.
func cleanName(n string) (string, error) {
	if n == "" || path.IsAbs(n) || strings.Contains(n, "\\") {
		return "", fmt.Errorf("bad path %q", n)
	}
	c := path.Clean(n)
	if c == ".." || strings.HasPrefix(c, "../") {
		return "", fmt.Errorf("path %q leaves the archive", n)
	}
	for _, r := range c {
		if r < 0x20 || r == 0x7f {
			return "", fmt.Errorf("path %q has control characters", n)
		}
	}
	return c, nil
}

func writeFile(root *os.Root, target string, r io.Reader, size int64, exec bool) error {
	mode := os.FileMode(0o400)
	if exec {
		mode = 0o500
	}
	// O_EXCL: a link planted by an earlier entry is not followed.
	w, err := root.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	n, err := io.Copy(w, io.LimitReader(r, size))
	if cerr := w.Close(); err == nil {
		err = cerr
	}
	if err == nil && n != size {
		err = fmt.Errorf("%s: short file", target)
	}
	return err
}

package storage

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/hobkeep/hobkeep/internal/catalog"
	"github.com/hobkeep/hobkeep/internal/home"
	"github.com/hobkeep/hobkeep/internal/manifest"
)

// Config is config/storage.json.
type Config struct {
	// ModelsDir is the models folder when it is not the default one
	// inside the hobkeep directory.
	ModelsDir string `json:"models_dir,omitempty"`
}

func configPath(root string) string { return filepath.Join(home.At(root).Config, "storage.json") }

// Load reads the storage config; a missing file is the default.
func Load(root string) (Config, error) {
	var c Config
	b, err := os.ReadFile(configPath(root)) // #nosec G304 -- our own config dir
	if errors.Is(err, fs.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return c, fmt.Errorf("%s: %w", configPath(root), err)
	}
	if c.ModelsDir != "" && (!filepath.IsAbs(c.ModelsDir) || filepath.Clean(c.ModelsDir) != c.ModelsDir) {
		return c, fmt.Errorf("%s: models_dir must be a clean absolute path", configPath(root))
	}
	return c, nil
}

// ModelsDir is the models folder in use: the configured one, else the
// default inside the hobkeep directory. It does not touch the folder.
func ModelsDir(root string) (string, error) {
	c, err := Load(root)
	if err != nil {
		return "", err
	}
	if c.ModelsDir != "" {
		return c.ModelsDir, nil
	}
	return home.At(root).Models, nil
}

// ErrModelsDir marks a configured models folder that cannot be used.
var ErrModelsDir = errors.New("models folder unusable")

// CheckModelsDir verifies a configured models folder before use: a plain
// directory (no symlink), private, owned by this user, carrying the marker
// of this install. A missing folder usually means a drive is unplugged.
func CheckModelsDir(dir, installID string) error {
	if err := checkModelsDir(dir, installID); err != nil {
		return fmt.Errorf("%w: %w", ErrModelsDir, err)
	}
	return nil
}

func checkModelsDir(dir, installID string) error {
	fi, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("the models folder %s is missing; is its drive connected? (hobkeep storage set-models-dir changes it)", dir)
	}
	if err != nil {
		return err
	}
	if fi.Mode()&fs.ModeSymlink != 0 || !fi.IsDir() {
		return fmt.Errorf("the models folder %s is not a plain directory; refusing it", dir)
	}
	if id, err := home.ReadInstallID(dir); err != nil || id != installID {
		return fmt.Errorf("the models folder %s does not carry this install's marker; refusing it", dir)
	}
	if err := home.CheckPrivate(dir); err != nil {
		return err
	}
	return checkOwner(dir, fi)
}

// ErrModelsPresent means the current models folder still holds models.
var ErrModelsPresent = errors.New("the current models folder holds models")

// SetModelsDir makes dir the models folder. dir must be an absolute path
// whose parent exists; dir itself is created (0700, with this install's
// marker) or must be an empty folder, or one this install already owns.
// The default folder inside the hobkeep directory resets the setting.
//
// Models are not moved: a change is refused while the current folder
// holds any, so no download is ever split across two places.
func SetModelsDir(root string, man *manifest.Manifest, installID, dir string) (string, error) {
	if !filepath.IsAbs(dir) {
		return "", errors.New("the models folder must be an absolute path")
	}
	dir = filepath.Clean(dir)
	l := home.At(root)
	cur, err := ModelsDir(root)
	if err != nil {
		return "", err
	}
	// Resolve symlinks in the parent once, now, and store the real path,
	// so a later change to a link cannot move the folder.
	parent, err := filepath.EvalSymlinks(filepath.Dir(dir))
	if err != nil {
		return "", fmt.Errorf("the folder above %s: %w", dir, err)
	}
	dir = filepath.Join(parent, filepath.Base(dir))
	def := l.Models
	if r, err := filepath.EvalSymlinks(l.Root); err == nil {
		def = filepath.Join(r, "models")
	}
	if dir == cur || (dir == def && cur == l.Models) {
		return cur, nil
	}
	if has, err := hasModels(cur); err != nil {
		return "", err
	} else if has {
		return "", fmt.Errorf("%w (%s); move or remove them first, then set the folder and pull again", ErrModelsPresent, cur)
	}
	if dir == def {
		return l.Models, writeConfig(root, Config{})
	}
	if rel, err := filepath.Rel(parentOrSelf(l.Root), dir); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errors.New("a models folder inside the hobkeep directory must be the default one")
	}
	if err := checkParent(parent); err != nil {
		return "", err
	}

	fi, err := os.Lstat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		attrs := map[string]string{manifest.AttrClass: manifest.ClassModels}
		err := man.Record(manifest.KindModelsDir, dir, attrs, func() error {
			if err := os.Mkdir(dir, 0o700); err != nil {
				return err
			}
			return home.WriteMarker(dir, installID)
		})
		if err != nil {
			return "", err
		}
	case err != nil:
		return "", err
	case fi.Mode()&fs.ModeSymlink != 0 || !fi.IsDir():
		return "", fmt.Errorf("%s is not a plain directory", dir)
	default:
		id, idErr := home.ReadInstallID(dir)
		switch {
		case idErr == nil && id == installID:
		case idErr == nil:
			return "", fmt.Errorf("%s belongs to another hobkeep install", dir)
		default:
			entries, err := os.ReadDir(dir)
			if err != nil {
				return "", err
			}
			if len(entries) > 0 {
				return "", fmt.Errorf("%s is not empty; choose a new or empty folder", dir)
			}
			attrs := map[string]string{manifest.AttrClass: manifest.ClassModels}
			err = man.Record(manifest.KindModelsDir, dir, attrs, func() error {
				if err := os.Chmod(dir, 0o700); err != nil { // #nosec G302 -- a directory: 0700 is owner-only
					return err
				}
				return home.WriteMarker(dir, installID)
			})
			if err != nil {
				return "", err
			}
		}
	}
	if err := CheckModelsDir(dir, installID); err != nil {
		return "", fmt.Errorf("%w; the drive's filesystem may not keep Unix permissions (exFAT, FAT32 and NTFS without permission mapping do not): use ext4, APFS or similar", err)
	}
	return dir, writeConfig(root, Config{ModelsDir: dir})
}

func parentOrSelf(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

func writeConfig(root string, c Config) error {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	p := configPath(root)
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil { // #nosec G703 -- fixed name in our own config dir
		return err
	}
	return os.Rename(tmp, p)
}

// hasModels reports whether dir holds any model or partial download.
func hasModels(dir string) (bool, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, e := range entries {
		if n := e.Name(); strings.HasSuffix(n, ".gguf") || strings.HasSuffix(n, ".part") {
			return true, nil
		}
	}
	return false, nil
}

// Need is the bytes still to download for files into dir: a file already
// there at full size costs nothing, a partial download only its rest.
func Need(dir string, files []catalog.File) uint64 {
	var n uint64
	for _, f := range files {
		size := uint64(max(f.Size, 0))
		if fi, err := os.Lstat(filepath.Join(dir, f.Name)); err == nil && fi.Mode().IsRegular() && fi.Size() == f.Size {
			continue
		}
		if fi, err := os.Lstat(filepath.Join(dir, "."+f.Name+".part")); err == nil && fi.Mode().IsRegular() && fi.Size() > 0 && fi.Size() < f.Size {
			size -= uint64(fi.Size()) // #nosec G115 -- checked positive above
		}
		n += size
	}
	return n
}

// Installed is the bytes of models in dir.
func Installed(dir string) uint64 {
	var n uint64
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if fi, err := e.Info(); err == nil && fi.Mode().IsRegular() && strings.HasSuffix(e.Name(), ".gguf") {
			n += uint64(fi.Size()) // #nosec G115 -- a regular file size is not negative
		}
	}
	return n
}

// VolumeOf returns the volume holding path, from the nearest folder that
// exists.
func VolumeOf(path string) (Volume, error) {
	p := filepath.Clean(path)
	for {
		if _, err := os.Stat(p); err == nil {
			break
		}
		up := filepath.Dir(p)
		if up == p {
			return Volume{}, fmt.Errorf("no existing folder above %s", path)
		}
		p = up
	}
	total, free, err := usage(p)
	if err != nil {
		return Volume{}, fmt.Errorf("free space of %s: %w", p, err)
	}
	return Volume{Path: path, Total: total, Free: free}, nil
}

// Status describes the models folder and its drive.
type Status struct {
	ModelsDir string `json:"models_dir"`
	// Default is true for the folder inside the hobkeep directory.
	Default        bool   `json:"default"`
	Volume         Volume `json:"volume"`
	InstalledBytes uint64 `json:"installed_bytes"`
	// Error is set when the folder cannot be used, such as a drive that
	// is not connected.
	Error string `json:"error,omitempty"`
}

// Describe reports on the models folder of the hobkeep directory at root.
func Describe(root string) (Status, error) {
	dir, err := ModelsDir(root)
	if err != nil {
		return Status{}, err
	}
	s := Status{ModelsDir: dir, Default: dir == home.At(root).Models}
	if !s.Default {
		if id, err := home.ReadInstallID(root); err == nil {
			if err := CheckModelsDir(dir, id); err != nil {
				s.Error = err.Error()
			}
		}
	}
	if v, err := VolumeOf(dir); err == nil {
		s.Volume = v
	} else if s.Error == "" {
		s.Error = err.Error()
	}
	s.InstalledBytes = Installed(dir)
	return s, nil
}

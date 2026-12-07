package doctor

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/hobkeep/hobkeep/internal/bundle"
	"github.com/hobkeep/hobkeep/internal/home"
	"github.com/hobkeep/hobkeep/internal/storage"
	"github.com/hobkeep/hobkeep/internal/wsl"
)

// checkHome: the hobkeep directory and its secrets are private.
func checkHome(root string) []Result {
	const id, title = "home", "hobkeep directory is private"
	if root == "" {
		return []Result{result(id, title, Skip, "no hobkeep directory", "")}
	}
	if _, err := os.Lstat(root); errors.Is(err, fs.ErrNotExist) {
		return []Result{result(id, title, Skip, root+" does not exist yet", "")}
	}
	l := home.At(root)
	var bad []string
	for _, d := range append([]string{root}, l.Subdirs()...) {
		if _, err := os.Lstat(d); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err := home.CheckPrivate(d); err != nil {
			bad = append(bad, err.Error())
		}
	}
	out := []Result{}
	if len(bad) > 0 {
		out = append(out, result(id, title, Fail, joinMax(bad, 3), "chmod 700 each folder named; hobkeep never makes them wider"))
	} else {
		out = append(out, result(id, title, Pass, root, ""))
	}

	const sid, stitle = "secrets", "secret files are owner-only"
	if runtime.GOOS == "windows" {
		return append(out, result(sid, stitle, Skip, "file modes do not apply on Windows; the folder's ACL does", ""))
	}
	ents, err := os.ReadDir(l.Secrets)
	if err != nil {
		return append(out, result(sid, stitle, Skip, "no secrets yet", ""))
	}
	bad = nil
	for _, e := range ents {
		fi, err := os.Lstat(filepath.Join(l.Secrets, e.Name()))
		if err != nil {
			continue
		}
		switch {
		case fi.Mode()&fs.ModeSymlink != 0:
			bad = append(bad, e.Name()+" is a symlink")
		case fi.Mode().IsRegular() && fi.Mode().Perm()&0o077 != 0:
			bad = append(bad, fmt.Sprintf("%s has mode %v", e.Name(), fi.Mode().Perm()))
		}
	}
	if len(bad) > 0 {
		return append(out, result(sid, stitle, Fail, joinMax(bad, 3), "chmod 600 the files named, then rotate them: anyone who could read them may have them"))
	}
	return append(out, result(sid, stitle, Pass, fmt.Sprintf("%d file(s)", len(ents)), ""))
}

// checkDisk: the models folder is usable and its drive has room.
func checkDisk(root string) Result {
	const id, title = "disk", "models drive has room"
	st, err := storage.Describe(root)
	if err != nil {
		return result(id, title, Fail, err.Error(), "fix or remove config/storage.json")
	}
	if st.Error != "" {
		return result(id, title, Fail, st.Error, "connect the drive, or choose another folder: hobkeep storage set-models-dir")
	}
	v := st.Volume
	if v.Total == 0 {
		return result(id, title, Warn, "the drive's size is unknown", "")
	}
	used := float64(v.Total-v.Free) / float64(v.Total)
	detail := fmt.Sprintf("%s free of %s (%.0f%% used) at %s", storage.Bytes(v.Free), storage.Bytes(v.Total), used*100, st.ModelsDir)
	switch {
	case v.Free < storage.Margin(v.Total):
		return result(id, title, Fail, detail, "free space on the drive, or move models: hobkeep storage set-models-dir")
	case used > storage.WarnAbove:
		return result(id, title, Warn, detail, "the drive is over 80% full; downloads may be refused")
	}
	return result(id, title, Pass, detail, "")
}

// checkCatalog: the signed catalog in use has not expired.
func checkCatalog(root string, now time.Time) Result {
	const id, title = "catalog", "model catalog is current"
	if !bundle.Configured() {
		return result(id, title, Skip, "this build has no signed catalog; the built-in one is used", "")
	}
	st, err := bundle.ReadStatus(root)
	if err != nil {
		return result(id, title, Warn, err.Error(), "hobkeep update check")
	}
	switch {
	case st.LastGood.IsZero():
		return result(id, title, Warn, "no signed catalog fetched yet", "hobkeep update check")
	case st.Stale(now):
		return result(id, title, Warn, "the signed catalog expired "+st.Expires.Format(time.DateOnly), "hobkeep update check")
	}
	return result(id, title, Pass, fmt.Sprintf("version %d, published %s", st.Version, st.Published), "")
}

// checkWSL: inside WSL, the distro is locked down.
func checkWSL(read func() ([]byte, error)) Result {
	const id, title = "wsl", "WSL distro is locked down"
	if read == nil {
		return result(id, title, Skip, "not running in WSL", "")
	}
	b, err := read()
	if err != nil {
		b = nil // a missing wsl.conf has none of the settings
	}
	if bad := wsl.CheckConf(b); len(bad) > 0 {
		return result(id, title, Warn, joinMax(bad, 4),
			"this distro can reach Windows (drives, programs); hobkeep's own distro sets these: see hobkeep wsl conf")
	}
	return result(id, title, Pass, "automount and interop off", "")
}

// InWSL reports whether this process runs inside WSL.
func InWSL() bool {
	b, err := os.ReadFile("/proc/sys/kernel/osrelease")
	return err == nil && strings.Contains(strings.ToLower(string(b)), "microsoft")
}

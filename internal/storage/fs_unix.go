//go:build !windows

package storage

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

func usage(path string) (total, free uint64, err error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	bs := uint64(st.Bsize) // #nosec G115 -- block size is positive
	return st.Blocks * bs, st.Bavail * bs, nil
}

// checkOwner requires dir to belong to this user. Drives mounted without
// Unix ownership (exFAT, FAT32) report the mounting user or root.
func checkOwner(dir string, fi fs.FileInfo) error {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	if uid := os.Getuid(); int64(st.Uid) != int64(uid) {
		return fmt.Errorf("%s is owned by uid %d, not this user (%d)", dir, st.Uid, uid)
	}
	return nil
}

// checkParent refuses a parent other users can write to without the sticky
// bit: they could rename the models folder away and put their own in its
// place.
func checkParent(parent string) error {
	fi, err := os.Stat(parent)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", parent)
	}
	if m := fi.Mode(); m.Perm()&0o002 != 0 && m&fs.ModeSticky == 0 {
		return fmt.Errorf("%s is writable by every user without the sticky bit; choose another place", parent)
	}
	return nil
}

// SameVolume reports whether path (or its nearest folder that can be
// read) is on the filesystem mounted at mount.
func SameVolume(path, mount string) bool {
	var a, b unix.Stat_t
	if unix.Stat(mount, &b) != nil {
		return false
	}
	for p := path; ; {
		if unix.Stat(p, &a) == nil {
			return a.Dev == b.Dev
		}
		up := filepath.Dir(p)
		if up == p {
			return false
		}
		p = up
	}
}

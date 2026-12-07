//go:build windows

package storage

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

func usage(path string) (total, free uint64, err error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, 0, err
	}
	var avail, tot, totFree uint64
	if err := windows.GetDiskFreeSpaceEx(p, &avail, &tot, &totFree); err != nil {
		return 0, 0, err
	}
	return tot, avail, nil
}

// On Windows the folder's ACL is what keeps it private; the hobkeep
// directory sets it at install (see the WSL2 lockdown work).
func checkOwner(string, fs.FileInfo) error { return nil }

func checkParent(parent string) error {
	fi, err := os.Stat(parent)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", parent)
	}
	return nil
}

// SameVolume reports whether path is on the drive mounted at mount.
func SameVolume(path, mount string) bool {
	a, b := filepath.VolumeName(path), filepath.VolumeName(mount)
	return a != "" && strings.EqualFold(a, b)
}

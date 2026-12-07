//go:build !windows

package engine

import (
	"fmt"
	"io/fs"
	"os"
	"syscall"
)

func checkOwner(dir string, fi fs.FileInfo) error {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("cannot determine owner of %s", dir)
	}
	if uid := os.Getuid(); int(st.Uid) != uid {
		return fmt.Errorf("socket directory %s is owned by uid %d, not the current user (uid %d)", dir, st.Uid, uid)
	}
	return nil
}

func checkGroup(dir string, fi fs.FileInfo, gid int) error {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("cannot determine group of %s", dir)
	}
	if int(st.Gid) != gid {
		return fmt.Errorf("socket directory %s has group %d, expected %d", dir, st.Gid, gid)
	}
	return nil
}

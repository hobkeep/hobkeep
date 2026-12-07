package doctor

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
)

// CheckSocket: the engine socket and its folder let no other user in.
// The user engine's socket is 0600 in a 0700 folder; the service's is
// 0660 for the hobkeep group in a 0750 folder.
func CheckSocket(path string) Result {
	const id, title = "socket", "engine socket is private"
	if runtime.GOOS == "windows" {
		return result(id, title, Skip, "on Windows the engine refuses to start unless the socket folder's ACL is private", "")
	}
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return result(id, title, Skip, "the engine is not running", "")
	}
	if err != nil {
		return result(id, title, Fail, err.Error(), "")
	}
	if fi.Mode()&fs.ModeSocket == 0 {
		return result(id, title, Fail, path+" is not a socket", "stop the engine and remove "+path)
	}
	if p := fi.Mode().Perm(); p&0o007 != 0 {
		return result(id, title, Fail, fmt.Sprintf("%s has mode %v: other users can talk to the engine", path, p), "chmod o-rwx "+path+", then restart the engine")
	}
	dir := filepath.Dir(path)
	di, err := os.Lstat(dir)
	if err != nil {
		return result(id, title, Fail, err.Error(), "")
	}
	if di.Mode()&fs.ModeSymlink != 0 || !di.IsDir() {
		return result(id, title, Fail, dir+" is not a plain directory", "")
	}
	if p := di.Mode().Perm(); p&0o007 != 0 || p&0o020 != 0 {
		return result(id, title, Fail, fmt.Sprintf("%s has mode %v", dir, p), "chmod 700 (750 for the service) "+dir)
	}
	return result(id, title, Pass, fmt.Sprintf("%s %v in %s %v", path, fi.Mode().Perm(), dir, di.Mode().Perm()), "")
}

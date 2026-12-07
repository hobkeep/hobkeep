package engine

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"time"
)

// ErrAlreadyRunning is returned by Listen when another engine is already
// serving on the socket path.
var ErrAlreadyRunning = errors.New("engine already running")

// Listen creates the engine's Unix domain socket at path.
//
// The parent directory is created with 0700 permissions and must be owned by
// the current user and not accessible to group or others; otherwise Listen
// refuses to start. A stale socket left behind by a crashed engine is removed,
// but anything that is not a socket is never deleted.
func Listen(path string) (net.Listener, error) {
	return ListenGroup(path, "")
}

// ListenGroup is Listen for the system service. With group set, the socket
// directory must already exist (systemd creates it), be owned by the
// current user and group, and have no permissions for others (0750); the
// socket is made 0660 and group-owned, so members of group can connect.
// Group membership is control of the stack: admin-equivalent for hobkeep,
// not for the machine.
//
// Every accepted connection is also checked against the peer's
// credentials: the engine's own user, root, or (with group) a member of
// group. Anything else is closed before a byte is read.
func ListenGroup(path, group string) (net.Listener, error) {
	dir := filepath.Dir(path)
	gid := -1
	if group != "" {
		if runtime.GOOS != "linux" {
			return nil, errors.New("a socket group is supported on Linux only")
		}
		g, err := user.LookupGroup(group)
		if err != nil {
			return nil, fmt.Errorf("socket group: %w", err)
		}
		if gid, err = strconv.Atoi(g.Gid); err != nil {
			return nil, fmt.Errorf("socket group %s: bad gid %q", group, g.Gid)
		}
		if err := checkGroupDir(dir, gid); err != nil {
			return nil, err
		}
	} else {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("create socket directory: %w", err)
		}
		if err := checkPrivateDir(dir); err != nil {
			return nil, err
		}
	}
	if err := removeStaleSocket(path); err != nil {
		return nil, err
	}

	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, fmt.Errorf("listen on %s: %w", path, err)
	}
	if runtime.GOOS != "windows" {
		mode := os.FileMode(0o600)
		if gid >= 0 {
			// The service runs with the socket group as its primary group,
			// so the socket already has it; chown only otherwise (the
			// service's system call filter refuses chown).
			if fi, err := os.Lstat(path); err != nil || checkGroup(path, fi, gid) != nil {
				if err := os.Chown(path, -1, gid); err != nil {
					_ = ln.Close()
					return nil, fmt.Errorf("set socket group: %w", err)
				}
			}
			mode = 0o660
		}
		if err := os.Chmod(path, mode); err != nil {
			_ = ln.Close()
			return nil, fmt.Errorf("restrict socket permissions: %w", err)
		}
	}
	return &peerListener{Listener: ln, allow: peerPolicy(gid)}, nil
}

func checkGroupDir(dir string, gid int) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("socket directory %s is not a directory", dir)
	}
	if fi.Mode().Perm()&0o027 != 0 {
		return fmt.Errorf("socket directory %s has insecure permissions %s; expected 0750", dir, fi.Mode().Perm())
	}
	if err := checkOwner(dir, fi); err != nil {
		return err
	}
	return checkGroup(dir, fi, gid)
}

// peerListener drops connections whose peer the policy refuses.
type peerListener struct {
	net.Listener
	allow func(uid int) bool
}

func (l *peerListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		uid, err := peerUID(c)
		if errors.Is(err, errNoPeerCred) || (err == nil && l.allow(uid)) {
			return c, nil
		}
		_ = c.Close()
	}
}

// peerPolicy allows the engine's own user, root and, when gid >= 0, the
// members of that group as listed in the system group database.
func peerPolicy(gid int) func(int) bool {
	self := os.Getuid()
	return func(uid int) bool {
		if uid == self || uid == 0 {
			return true
		}
		if gid < 0 {
			return false
		}
		u, err := user.LookupId(strconv.Itoa(uid))
		if err != nil {
			return false
		}
		if u.Gid == strconv.Itoa(gid) {
			return true
		}
		ids, err := u.GroupIds()
		if err != nil {
			return false
		}
		return slices.Contains(ids, strconv.Itoa(gid))
	}
}

func checkPrivateDir(dir string) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("socket directory %s is not a directory", dir)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("socket directory %s has insecure permissions %s; expected 0700", dir, fi.Mode().Perm())
	}
	return checkOwner(dir, fi)
}

func removeStaleSocket(path string) error {
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if fi.IsDir() || fi.Mode().IsRegular() || fi.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("refusing to replace %s: not a socket", path)
	}
	conn, err := net.DialTimeout("unix", path, 500*time.Millisecond)
	if err == nil {
		_ = conn.Close()
		return fmt.Errorf("%w on %s", ErrAlreadyRunning, path)
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("remove stale socket: %w", err)
	}
	return nil
}

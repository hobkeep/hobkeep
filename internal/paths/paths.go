// Package paths resolves per-user filesystem locations used by hobkeep.
package paths

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
)

// EnvSocket overrides the engine socket path.
const EnvSocket = "HOBKEEP_SOCKET"

const socketName = "engine.sock"

// SystemSocket is where the system service's engine listens on Linux
// (created by `hobkeep system install`).
const SystemSocket = "/run/hobkeep/engine.sock"

// SocketPath returns the path of the engine's Unix domain socket.
//
// Resolution order: $HOBKEEP_SOCKET, then on Linux the system service's
// socket if it exists, then $XDG_RUNTIME_DIR/hobkeep on Linux,
// then the user cache directory (~/Library/Caches on macOS,
// %LocalAppData% on Windows, ~/.cache on Linux).
func SocketPath() (string, error) {
	if p := os.Getenv(EnvSocket); p != "" {
		return filepath.Clean(p), nil
	}
	if runtime.GOOS == "linux" {
		if fi, err := os.Lstat(SystemSocket); err == nil && fi.Mode()&os.ModeSocket != 0 {
			return SystemSocket, nil
		}
		if d := os.Getenv("XDG_RUNTIME_DIR"); d != "" && filepath.IsAbs(d) {
			return filepath.Join(d, "hobkeep", socketName), nil
		}
	}
	base, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	if base == "" {
		return "", errors.New("cannot determine user cache directory")
	}
	return filepath.Join(base, "hobkeep", socketName), nil
}

package game

import (
	"errors"
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

// StartWatcher starts hobkeep game watch hidden and leaves it running. Its
// children share its hidden console, so no window appears while it works.
func StartWatcher() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, "game", "watch", "--background") // #nosec G204 -- this program with fixed arguments
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW | windows.CREATE_NEW_PROCESS_GROUP}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// OnlyOne reports whether this is the user's only background watcher. The
// claim lasts until the process ends.
func OnlyOne() (bool, error) {
	name, err := windows.UTF16PtrFromString(`Local\hobkeep-game-watch`)
	if err != nil {
		return false, err
	}
	_, err = windows.CreateMutex(nil, false, name)
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		return false, nil
	}
	return err == nil, err
}

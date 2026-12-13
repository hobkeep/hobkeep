package wsl

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

// ModelsMount is where the distro mounts a models folder that is on a
// Windows drive. Unmounted it is an empty folder of root's, without a
// hobkeep marker, so the service refuses it instead of writing models into
// the distro's own disk.
const ModelsMount = "/var/lib/hobkeep/windows-models"

// DefaultModels is the models folder in the distro's own disk.
const DefaultModels = "/var/lib/hobkeep/data/models"

const fstabHeader = "# Written by hobkeep. The distro mounts only what is listed here.\n"

// MountModels makes the distro mount the Windows folder winPath at
// ModelsMount, at every start, and restarts the distro: containers see only
// mounts that were there before Docker started.
func MountModels(ctx context.Context, w WSL, s Session, winPath string, limit time.Duration) error {
	uid, err := insideID(ctx, w, "-u")
	if err != nil {
		return err
	}
	gid, err := insideID(ctx, w, "-g")
	if err != nil {
		return err
	}
	line, err := FstabLine(winPath, ModelsMount, uid, gid)
	if err != nil {
		return err
	}
	if _, err := runInside(ctx, w, "/usr/bin/install", "-d", "-o", "root", "-g", "root", "-m", "0755", ModelsMount); err != nil {
		return err
	}
	if err := writeFstab(ctx, s, fstabHeader+line+"\n"); err != nil {
		return err
	}
	if err := Restart(ctx, w, s, limit); err != nil {
		return err
	}
	if !ModelsMounted(ctx, w) {
		return fmt.Errorf("the distro could not mount %s", winPath)
	}
	return nil
}

// UnmountModels undoes MountModels and restarts the distro.
func UnmountModels(ctx context.Context, w WSL, s Session, limit time.Duration) error {
	if err := writeFstab(ctx, s, fstabHeader); err != nil {
		return err
	}
	return Restart(ctx, w, s, limit)
}

// ModelsMounted reports whether a Windows folder is mounted at ModelsMount.
func ModelsMounted(ctx context.Context, w WSL) bool {
	_, err := runInside(ctx, w, "/usr/bin/mountpoint", "-q", ModelsMount)
	return err == nil
}

// Restart stops the distro, starts it again, keeps it running and waits
// for the engine.
func Restart(ctx context.Context, w WSL, s Session, limit time.Duration) error {
	if err := Stop(ctx, w); err != nil {
		return err
	}
	if err := KeepRunning(s); err != nil {
		return fmt.Errorf("keeping the hobkeep distro running: %w", err)
	}
	return Ready(ctx, w, limit)
}

func writeFstab(ctx context.Context, s Session, text string) error {
	var msg strings.Builder
	if err := s.Attach(ctx, strings.NewReader(text), io.Discard, &msg, inside("root", "/usr/bin/dd", "of=/etc/fstab", "status=none")...); err != nil {
		return fmt.Errorf("writing the distro's fstab: %w: %s", err, strings.TrimSpace(msg.String()))
	}
	return nil
}

func insideID(ctx context.Context, w WSL, flag string) (int, error) {
	out, err := runInside(ctx, w, "/usr/bin/id", flag, "_hobkeep")
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(out)
	if err != nil || n <= 0 {
		return 0, errors.New("the distro has no _hobkeep user; run: hobkeep wsl install")
	}
	return n, nil
}

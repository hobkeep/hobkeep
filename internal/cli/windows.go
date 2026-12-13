package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/hobkeep/hobkeep/internal/catalog"
	"github.com/hobkeep/hobkeep/internal/doctor"
	"github.com/hobkeep/hobkeep/internal/game"
	"github.com/hobkeep/hobkeep/internal/home"
	"github.com/hobkeep/hobkeep/internal/install"
	"github.com/hobkeep/hobkeep/internal/manifest"
	"github.com/hobkeep/hobkeep/internal/storage"
	"github.com/hobkeep/hobkeep/internal/wsl"
)

// Replaced in tests.
var (
	wslSession   wsl.Session = wsl.SystemWSL{}
	osArgs                   = func() []string { return os.Args[1:] }
	readyWait                = 90 * time.Second
	startWatcher             = game.StartWatcher
)

// inDistro are the commands that, on Windows, run inside the hobkeep WSL
// distro. Everything else (wsl, update, hardware, doctor, uninstall) works
// on Windows itself.
var inDistro = map[string]bool{
	"hobkeep up": true, "hobkeep down": true, "hobkeep status": true, "hobkeep logs": true, "hobkeep ui": true,
	"hobkeep keys create": true, "hobkeep keys list": true, "hobkeep keys revoke": true, "hobkeep keys rotate": true,
	"hobkeep models list": true, "hobkeep models pull": true, "hobkeep models verify": true, "hobkeep models recommend": true, "hobkeep models choose": true,
	"hobkeep game on": true, "hobkeep game off": true, "hobkeep game status": true,
	"hobkeep game add": true, "hobkeep game remove": true,
	"hobkeep egress watch": true, "hobkeep storage": true, "hobkeep storage estimate": true,
}

// exitError carries the exit code of a command that already printed its
// own error.
type exitError int

func (e exitError) Error() string { return fmt.Sprintf("exit status %d", int(e)) }

// forwardToDistro makes the commands in inDistro run in the WSL distro.
// Flags are parsed here first, so a typo fails without starting WSL.
func forwardToDistro(root *cobra.Command) {
	for _, c := range root.Commands() {
		forwardToDistro(c)
		if !inDistro[c.CommandPath()] || c.RunE == nil {
			continue
		}
		c.RunE = func(cmd *cobra.Command, args []string) error {
			return runInDistro(cmd, args, strings.TrimPrefix(cmd.CommandPath(), "hobkeep "))
		}
	}
}

// distroRecorded reports whether hobkeep wsl install created the distro.
func distroRecorded() (bool, error) {
	root, err := home.Default()
	if err != nil {
		return false, err
	}
	p := home.At(root).Manifest
	if _, err := os.Stat(p); errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	m, err := manifest.Open(p)
	if err != nil {
		return false, err
	}
	defer m.Close()
	return m.Has(manifest.KindWSLDistro, wsl.DistroName), nil
}

// windowsVolume is replaced in tests.
var windowsVolume = storage.VolumeOf

// checkWindowsSpace checks a download against the Windows drive that holds
// the distro. Inside, the distro sees a virtual disk of 1 TB whatever the
// drive has left.
func checkWindowsSpace(out io.Writer, ids []string) error {
	dir, err := windowsModelsDir()
	if err != nil {
		return err
	}
	cat, err := catalog.Load()
	if err != nil {
		return err
	}
	var need uint64
	for _, id := range ids {
		if m, ok := cat.Model(id); ok {
			need += uint64(m.Size()) // #nosec G115 -- catalog sizes are validated positive
		}
	}
	v, err := windowsVolume(dir)
	if err != nil {
		return err
	}
	e := storage.EstimateFor(v, need)
	if !e.Fits {
		return fmt.Errorf("not enough space on the Windows drive that holds the models: %s", e.Reason)
	}
	if on, err := modelsOnWindowsDrive(); err != nil || on != "" {
		return err // the distro sees that drive itself and shows the numbers
	}
	fmt.Fprintf(out, "Windows drive: %s free now, %s after the download. (The free space shown below is the distro's virtual disk.)\n",
		storage.Bytes(v.Free), storage.Bytes(e.FreeAfter))
	return nil
}

// windowsModelsDir is the Windows folder whose drive fills up as models are
// downloaded: the chosen one, or the hobkeep folder with the distro's disk.
func windowsModelsDir() (string, error) {
	root, err := home.Default()
	if err != nil {
		return "", err
	}
	return storage.ModelsDir(root)
}

// modelsOnWindowsDrive is the chosen models folder, or "" when models are
// in the distro's own disk.
func modelsOnWindowsDrive() (string, error) {
	root, err := home.Default()
	if err != nil {
		return "", err
	}
	c, err := storage.Load(root)
	return c.ModelsDir, err
}

// setWindowsModelsDir keeps models in a folder on a Windows drive, or, for
// "default", in the distro's own disk again. hobkeep.exe creates the folder
// with its marker, so uninstall knows it; the distro gets one subfolder of
// it and puts its own marker there.
func setWindowsModelsDir(cmd *cobra.Command, path string) error {
	ctx, out := cmd.Context(), cmd.OutOrStdout()
	ok, err := distroRecorded()
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("create hobkeep's WSL distro first: hobkeep wsl install")
	}
	root, err := home.Default()
	if err != nil {
		return err
	}
	old, err := modelsOnWindowsDrive()
	if err != nil {
		return err
	}
	if path != "default" {
		if path, err = filepath.Abs(path); err != nil {
			return err
		}
		if path == old {
			fmt.Fprintf(out, "Models folder: %s (unchanged).\n", old)
			return nil
		}
		// Refuse a bad path before anything stops.
		if _, err := wsl.FstabLine(drivePath(filepath.Join(path, distroModels)), wsl.ModelsMount, 1, 1); err != nil {
			return err
		}
	}
	fmt.Fprintln(cmd.ErrOrStderr(), "Restarting the hobkeep distro; the stack stops. Start it again with hobkeep up.")
	if err := wsl.KeepRunning(wslSession); err != nil {
		return err
	}
	if err := wsl.Ready(ctx, wslRunner, readyWait); err != nil {
		return err
	}
	inner := func(dir string) error {
		var msg bytes.Buffer
		if err := wsl.Hobkeep(ctx, wslSession, nil, &msg, &msg, "storage", "set-models-dir", "--yes", dir); err != nil {
			return fmt.Errorf("%w: %s", err, strings.TrimSpace(msg.String()))
		}
		return nil
	}
	// Back to the distro's own disk first. This is also what refuses while
	// the old folder still holds models.
	if err := inner(wsl.DefaultModels); err != nil {
		return err
	}
	if old != "" {
		if _, err := install.SetModelsDir(root, home.At(root).Models); err != nil {
			return err
		}
		if err := wsl.UnmountModels(ctx, wslRunner, wslSession, readyWait); err != nil {
			return err
		}
	}
	if path == "default" {
		fmt.Fprintln(out, "Models folder: the distro's own disk.")
		return nil
	}

	set := func() error {
		if _, err := install.SetModelsDir(root, path); err != nil {
			return err
		}
		sub := filepath.Join(path, distroModels)
		if err := os.Mkdir(sub, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		if err := wsl.MountModels(ctx, wslRunner, wslSession, drivePath(sub), readyWait); err != nil {
			return err
		}
		return inner(wsl.ModelsMount)
	}
	if err := set(); err != nil {
		// Leave a working install: models in the distro's disk.
		undo := context.WithoutCancel(ctx)
		_, e1 := install.SetModelsDir(root, home.At(root).Models)
		e2 := wsl.UnmountModels(undo, wslRunner, wslSession, readyWait)
		return errors.Join(err, e1, e2)
	}
	fmt.Fprintf(out, "Models folder: %s. Start the stack again with hobkeep up.\n", path)
	return nil
}

// drivePath is replaced in tests, whose folders have no drive letter.
var drivePath = func(p string) string { return p }

// distroModels is the subfolder of the Windows models folder that the
// distro mounts.
const distroModels = "models"

func runInDistro(cmd *cobra.Command, args []string, name string) error {
	ctx := cmd.Context()
	ok, err := distroRecorded()
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("on Windows the stack runs in hobkeep's own WSL distro; create it first with: hobkeep wsl install")
	}
	onDrive, err := modelsOnWindowsDrive()
	if err != nil {
		return err
	}
	if onDrive != "" && name != "down" && name != "logs" {
		if _, err := os.Stat(onDrive); err != nil {
			return fmt.Errorf("the models folder %s is missing; is its drive connected? (hobkeep storage set-models-dir changes it)", onDrive)
		}
	}
	if name == "models pull" {
		if err := checkWindowsSpace(cmd.ErrOrStderr(), args); err != nil {
			return err
		}
	}
	args = osArgs()
	if name == "models choose" {
		dir, err := windowsModelsDir()
		if err != nil {
			return err
		}
		v, err := windowsVolume(dir)
		if err != nil {
			return err
		}
		args = append(slices.Clone(args), hostDriveArg(v))
	}
	if name == "up" {
		if err := wsl.KeepRunning(wslSession); err != nil {
			return fmt.Errorf("keeping the hobkeep distro running: %w", err)
		}
	}
	err = wsl.Ready(ctx, wslRunner, readyWait)
	if err != nil && name == "up" && ctx.Err() == nil {
		// Once in a while WSL brings a distro up with systemd stuck, and
		// only a restart helps. Nothing is lost: the engine is not running.
		fmt.Fprintln(cmd.ErrOrStderr(), "The hobkeep distro did not start properly; restarting it once...")
		if os.Getenv("HOBKEEP_DEBUG") != "" {
			fmt.Fprintln(cmd.ErrOrStderr(), wsl.BootState(ctx, wslRunner))
		}
		if err := wsl.Stop(ctx, wslRunner); err != nil {
			return err
		}
		if err := wsl.KeepRunning(wslSession); err != nil {
			return fmt.Errorf("keeping the hobkeep distro running: %w", err)
		}
		err = wsl.Ready(ctx, wslRunner, readyWait)
	}
	if err != nil {
		return err
	}
	if onDrive != "" && name == "up" && !wsl.ModelsMounted(ctx, wslRunner) {
		// The distro started before the drive was connected.
		if err := wsl.Restart(ctx, wslRunner, wslSession, readyWait); err != nil {
			return err
		}
	}
	if onDrive != "" && name == "storage" {
		fmt.Fprintf(cmd.ErrOrStderr(), "Models are kept in %s on Windows, which the distro sees as %s.\n", onDrive, wsl.ModelsMount)
	}
	err = wsl.Hobkeep(ctx, wslSession, cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr(), args...)
	if code, ok := wsl.ExitCode(err); ok {
		return exitError(code)
	}
	if err != nil {
		return err
	}
	if name == "up" || name == "game add" {
		// It ends by itself when there are no games to watch for.
		if err := startWatcher(); err != nil {
			fmt.Fprintf(cmd.ErrOrStderr(), "warning: not watching for games: %v\n", err)
		}
	}
	if name == "down" {
		return wsl.Stop(ctx, wslRunner)
	}
	return nil
}

// distroDoctor runs hobkeep doctor inside the distro. It returns nil when
// there is no distro, or no service in it, to check.
func distroDoctor(ctx context.Context, skipEgress bool) []doctor.Result {
	if ok, err := distroRecorded(); err != nil || !ok {
		return nil
	}
	fail := func(err error) []doctor.Result {
		return []doctor.Result{{ID: "distro", Title: "Inside the distro", Status: doctor.Fail, Detail: err.Error(), Fix: "hobkeep wsl install"}}
	}
	if err := wsl.Ready(ctx, wslRunner, 2*time.Minute); err != nil {
		return fail(err)
	}
	args := []string{"doctor", "--json"}
	if skipEgress {
		args = append(args, "--skip-egress")
	}
	var out, errOut bytes.Buffer
	err := wsl.Hobkeep(ctx, wslSession, nil, &out, &errOut, args...)
	var rep doctor.Report
	// Failed checks exit non-zero, with the report on stdout all the same.
	if jerr := json.Unmarshal(out.Bytes(), &rep); jerr != nil {
		return fail(fmt.Errorf("doctor: %w %s", errors.Join(err, jerr), strings.TrimSpace(errOut.String())))
	}
	for i := range rep.Results {
		rep.Results[i].ID = "distro-" + rep.Results[i].ID
		rep.Results[i].Title = "Distro: " + rep.Results[i].Title
	}
	return rep.Results
}

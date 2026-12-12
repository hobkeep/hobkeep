package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/hobkeep/hobkeep/internal/catalog"
	"github.com/hobkeep/hobkeep/internal/doctor"
	"github.com/hobkeep/hobkeep/internal/home"
	"github.com/hobkeep/hobkeep/internal/manifest"
	"github.com/hobkeep/hobkeep/internal/storage"
	"github.com/hobkeep/hobkeep/internal/wsl"
)

// Replaced in tests.
var (
	wslSession wsl.Session = wsl.SystemWSL{}
	osArgs                 = func() []string { return os.Args[1:] }
	readyWait              = 90 * time.Second
)

// inDistro are the commands that, on Windows, run inside the hobkeep WSL
// distro. Everything else (wsl, update, hardware, doctor, uninstall) works
// on Windows itself.
var inDistro = map[string]bool{
	"hobkeep up": true, "hobkeep down": true, "hobkeep status": true,
	"hobkeep keys create": true, "hobkeep keys list": true, "hobkeep keys revoke": true, "hobkeep keys rotate": true,
	"hobkeep models list": true, "hobkeep models pull": true, "hobkeep models recommend": true, "hobkeep models choose": true,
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
	root, err := home.Default()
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
	v, err := windowsVolume(root)
	if err != nil {
		return err
	}
	e := storage.EstimateFor(v, need)
	if !e.Fits {
		return fmt.Errorf("not enough space on the Windows drive holding the hobkeep distro: %s", e.Reason)
	}
	fmt.Fprintf(out, "Windows drive: %s free now, %s after the download. (The free space shown below is the distro's virtual disk.)\n",
		storage.Bytes(v.Free), storage.Bytes(e.FreeAfter))
	return nil
}

func runInDistro(cmd *cobra.Command, args []string, name string) error {
	ctx := cmd.Context()
	ok, err := distroRecorded()
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("on Windows the stack runs in hobkeep's own WSL distro; create it first with: hobkeep wsl install")
	}
	if name == "models pull" {
		if err := checkWindowsSpace(cmd.ErrOrStderr(), args); err != nil {
			return err
		}
	}
	args = osArgs()
	if name == "models choose" {
		root, err := home.Default()
		if err != nil {
			return err
		}
		v, err := windowsVolume(root)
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
	err = wsl.Hobkeep(ctx, wslSession, cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr(), args...)
	if code, ok := wsl.ExitCode(err); ok {
		return exitError(code)
	}
	if err != nil {
		return err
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

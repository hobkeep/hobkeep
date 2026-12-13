package cli

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hobkeep/hobkeep/internal/home"
	"github.com/hobkeep/hobkeep/internal/install"
	"github.com/hobkeep/hobkeep/internal/manifest"
	"github.com/hobkeep/hobkeep/internal/storage"
	"github.com/hobkeep/hobkeep/internal/wsl"
)

func TestWindowsModelsDir(t *testing.T) {
	w := &cliWSL{}
	oldW, oldPS, oldOS, oldArgs, oldPath := wslRunner, psRunner, hostOS, osArgs, drivePath
	wslRunner, psRunner, hostOS = w, &cliPS{inbound: "Block"}, "windows"
	drivePath = func(p string) string { return "E:" + filepath.ToSlash(strings.TrimPrefix(p, filepath.VolumeName(p))) }
	t.Cleanup(func() { wslRunner, psRunner, hostOS, osArgs, drivePath = oldW, oldPS, oldOS, oldArgs, oldPath })
	useSession(t, w)
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(tmp, "hobkeep")
	t.Setenv(home.EnvHome, root)
	var inner []string
	holdsModels := false
	w.hobkeep = func(args []string, out io.Writer) error {
		inner = append(inner, strings.Join(args, " "))
		if holdsModels && strings.HasSuffix(inner[len(inner)-1], wsl.DefaultModels) {
			_, _ = io.WriteString(out, "the current models folder holds models")
			return errors.New("exit status 1")
		}
		return nil
	}
	run := func(args ...string) (string, error) {
		osArgs = func() []string { return args }
		inner = nil
		_, errOut, err := runCLI(t, args...)
		return errOut, err
	}
	configured := func() string {
		c, err := storage.Load(root)
		if err != nil {
			t.Fatal(err)
		}
		return c.ModelsDir
	}

	big := filepath.Join(tmp, "big drive")
	if _, err := run("storage", "set-models-dir", big); err == nil || !strings.Contains(err.Error(), "wsl install") {
		t.Fatalf("no distro: %v", err)
	}
	_, man, err := install.PrepareHome(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := man.Record(manifest.KindWSLDistro, wsl.DistroName, nil, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	_ = man.Close()

	// A failed mount leaves models in the distro's disk.
	w.noMount = true
	if _, err := run("storage", "set-models-dir", big); err == nil || configured() != "" || strings.Contains(w.fstab, "drvfs") {
		t.Fatalf("failed mount: %v, configured %q, fstab %q", err, configured(), w.fstab)
	}
	w.noMount = false

	if _, err := run("storage", "set-models-dir", big); err != nil {
		t.Fatal(err)
	}
	if want := []string{"storage set-models-dir --yes " + wsl.DefaultModels, "storage set-models-dir --yes " + wsl.ModelsMount}; strings.Join(inner, "|") != strings.Join(want, "|") {
		t.Errorf("in the distro: %q", inner)
	}
	if configured() != big || !strings.Contains(w.fstab, `big\040drive/models `+wsl.ModelsMount+" drvfs ") || !strings.Contains(w.fstab, "uid=995,") {
		t.Errorf("configured %q, fstab %q", configured(), w.fstab)
	}
	if fi, err := os.Stat(filepath.Join(big, distroModels)); err != nil || !fi.IsDir() {
		t.Errorf("subfolder: %v", err)
	}

	// Space is counted on that drive.
	oldVol := windowsVolume
	var asked string
	windowsVolume = func(p string) (storage.Volume, error) {
		asked = p
		return storage.Volume{Total: 1 << 42, Free: 1 << 41}, nil
	}
	_, err = run("models", "pull", "stories15m-q4_0")
	windowsVolume = oldVol
	if err != nil || asked != big {
		t.Errorf("pull checked %q: %v", asked, err)
	}

	// A drive connected after the distro started is mounted by up.
	w.mounted, w.terminated = false, false
	if _, err := run("up"); err != nil || !w.mounted {
		t.Errorf("up without the mount: %v, mounted %v", err, w.mounted)
	}
	// A missing drive stops up, but not down.
	away := big + " away"
	if err := os.Rename(big, away); err != nil {
		t.Fatal(err)
	}
	if _, err := run("up"); err == nil || !strings.Contains(err.Error(), "drive connected") || len(inner) != 0 {
		t.Errorf("up without the drive: %v", err)
	}
	if _, err := run("down"); err != nil {
		t.Errorf("down without the drive: %v", err)
	}
	if err := os.Rename(away, big); err != nil {
		t.Fatal(err)
	}

	// Going back is refused while there are models, then works.
	holdsModels = true
	if _, err := run("storage", "set-models-dir", "default"); err == nil || !strings.Contains(err.Error(), "holds models") || configured() != big {
		t.Errorf("default with models: %v", err)
	}
	holdsModels = false
	if _, err := run("storage", "set-models-dir", "default"); err != nil || configured() != "" || strings.Contains(w.fstab, "drvfs") {
		t.Errorf("default: %v, configured %q, fstab %q", err, configured(), w.fstab)
	}
}

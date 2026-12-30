package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"time"

	"github.com/spf13/cobra"

	"github.com/hobkeep/hobkeep/internal/buildinfo"
	"github.com/hobkeep/hobkeep/internal/download"
	"github.com/hobkeep/hobkeep/internal/egress"
	"github.com/hobkeep/hobkeep/internal/home"
	"github.com/hobkeep/hobkeep/internal/install"
	"github.com/hobkeep/hobkeep/internal/manifest"
	"github.com/hobkeep/hobkeep/internal/wsl"
)

// Replaced in tests.
var (
	psRunner  wsl.PowerShell = wsl.SystemPowerShell{}
	wslRunner wsl.WSL        = wsl.SystemWSL{}
	hostOS                   = runtime.GOOS
	rootfsPin                = wsl.Rootfs
)

func newWSLCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "wsl",
		Short: "Lock down hobkeep's WSL distro and the WSL VM (Windows)",
		Args:  cobra.NoArgs,
	}

	conf := &cobra.Command{
		Use:   "conf",
		Short: "Print the /etc/wsl.conf for the hobkeep distro",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, err := cmd.OutOrStdout().Write(wsl.Conf())
			return err
		},
	}

	check := &cobra.Command{
		Use:   "check-conf [FILE]",
		Short: "Check a wsl.conf (default /etc/wsl.conf) has the lockdown settings",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			p := "/etc/wsl.conf"
			if len(args) == 1 {
				p = args[0]
			}
			b, err := os.ReadFile(p) // #nosec G304 -- a path the user names, read only
			if err != nil {
				return err
			}
			bad := wsl.CheckConf(b)
			for _, l := range bad {
				fmt.Fprintln(cmd.OutOrStdout(), l)
			}
			if len(bad) > 0 {
				return fmt.Errorf("%s: %d lockdown setting(s) wrong", p, len(bad))
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s: automount and interop are locked down\n", p)
			return nil
		},
	}

	var uid, gid int
	fstab := &cobra.Command{
		Use:   "fstab WINDOWS-FOLDER MOUNT-POINT",
		Short: "Print the fstab line mounting one Windows folder (noexec, private) into the distro",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			l, err := wsl.FstabLine(args[0], args[1], uid, gid)
			if err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), l)
			return nil
		},
	}
	fstab.Flags().IntVar(&uid, "uid", 0, "owner uid inside the distro")
	fstab.Flags().IntVar(&gid, "gid", 0, "owner gid inside the distro")

	fw := &cobra.Command{
		Use:   "firewall",
		Short: "Show the WSL VM's Hyper-V firewall inbound default",
		Long: "The Hyper-V firewall setting covers the whole WSL VM: every distro, not\n" +
			"only hobkeep's.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			a, err := wsl.InboundAction(cmd.Context(), psRunner)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "WSL VM inbound default: %s\n", a)
			return nil
		},
	}
	block := &cobra.Command{
		Use:   "block-inbound",
		Short: "Block inbound connections to the WSL VM (run as administrator; uninstall restores it)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			root, err := home.Default()
			if err != nil {
				return err
			}
			_, man, err := install.PrepareHome(root)
			if man != nil {
				defer man.Close()
			}
			if err != nil {
				return err
			}
			prev, err := wsl.BlockInbound(cmd.Context(), psRunner, man)
			if err != nil {
				if errors.Is(err, wsl.ErrNoHyperVFirewall) {
					return fmt.Errorf("%w; Windows Firewall rules for WSL are the fallback", err)
				}
				return err
			}
			if prev == wsl.ActionBlock {
				fmt.Fprintln(cmd.OutOrStdout(), "Inbound connections to the WSL VM were already blocked.")
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Inbound connections to the WSL VM are now blocked (was %s). hobkeep uninstall puts it back.\n", strconv.Quote(prev))
			return nil
		},
	}
	fw.AddCommand(block)

	var image, linuxBin string
	inst := &cobra.Command{
		Use:   "install [--image FILE]",
		Short: "Create the hobkeep WSL distro from the signed image (Windows)",
		Long: "Checks the image against the hash compiled into this hobkeep, imports it\n" +
			"as the WSL 2 distro \"hobkeep\" with its disk in the hobkeep folder, and\n" +
			"blocks inbound connections to the WSL VM (needs administrator; skipped\n" +
			"with a warning otherwise). Then it puts the Linux hobkeep of the same\n" +
			"release in the distro and installs the hobkeep service there, so hobkeep\n" +
			"up and the other stack commands work from Windows. Running it again\n" +
			"updates the service to this hobkeep's version. Every step is recorded, so hobkeep uninstall\n" +
			"removes the distro and its disk and restores the firewall.\n\n" +
			"Without --image and --linux-binary it downloads hobkeep-wsl-rootfs-<arch>.tar.gz from this\n" +
			"and hobkeep-linux-<arch> from this hobkeep's GitHub release (the download is logged like any other). The\n" +
			"compiled-in hashes are what authenticate them, wherever they came from.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if hostOS != "windows" {
				return fmt.Errorf("the WSL distro is installed from Windows (this is %s)", hostOS)
			}
			root, err := home.Default()
			if err != nil {
				return err
			}
			return installDistro(cmd, root, image, linuxBin)
		},
	}
	inst.Flags().StringVar(&image, "image", "", "use this image tarball instead of downloading it")
	inst.Flags().StringVar(&linuxBin, "linux-binary", "", "use this Linux hobkeep binary instead of downloading it")
	cmd.AddCommand(conf, check, fstab, fw, inst)
	return cmd
}

func privateDir(man *manifest.Manifest, dir string) error {
	if man.Has(manifest.KindDir, dir) {
		return home.CheckPrivate(dir)
	}
	return man.Record(manifest.KindDir, dir, nil, func() error {
		if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		return home.CheckPrivate(dir)
	})
}

// installDistro copies the image into the private hobkeep folder (so it
// cannot be swapped between the check and the import), imports it, removes
// the copy and blocks inbound connections to the WSL VM.
func installDistro(cmd *cobra.Command, root, image, linuxBin string) error {
	ctx, out := cmd.Context(), cmd.OutOrStdout()
	pin, err := rootfsPin(runtime.GOARCH)
	if err != nil {
		return err
	}
	l, man, err := install.PrepareHome(root)
	if man != nil {
		defer man.Close()
	}
	if err != nil {
		return err
	}
	if man.Has(manifest.KindWSLDistro, wsl.DistroName) {
		if ok, err := wsl.Installed(ctx, wslRunner); err == nil && ok {
			fmt.Fprintln(out, "The hobkeep WSL distro is already installed.")
			return installInDistro(cmd, l, man, linuxBin)
		}
	}
	dir := filepath.Join(l.Root, "wsl")
	disk := filepath.Join(dir, "disk")
	for _, d := range []string{dir, disk} {
		if err := privateDir(man, d); err != nil {
			return err
		}
	}
	staged := filepath.Join(dir, pin.File)
	err = man.Record(manifest.KindFile, staged, nil, func() error {
		if image != "" {
			return copyImage(image, staged, pin.Size)
		}
		return fetchImage(ctx, out, l, dir, pin)
	})
	if err != nil {
		return err
	}
	if image == "" {
		image = staged
	}
	defer os.Remove(staged)
	fmt.Fprintf(out, "Checking %s against the pinned SHA-256 %s...\n", filepath.Base(image), pin.SHA256)
	if err := wsl.Import(ctx, wslRunner, man, disk, staged, pin); err != nil {
		return err
	}
	fmt.Fprintf(out, "Imported the hobkeep WSL distro (Debian snapshot %s) into %s.\n", pin.Snapshot, disk)

	prev, err := wsl.BlockInbound(ctx, psRunner, man)
	switch {
	case err != nil:
		fmt.Fprintf(out, "Warning: inbound connections to the WSL VM are not blocked (%v).\n"+
			"Run as administrator: hobkeep wsl firewall block-inbound\n", err)
	case prev == wsl.ActionBlock:
		fmt.Fprintln(out, "Inbound connections to the WSL VM were already blocked.")
	default:
		fmt.Fprintln(out, "Inbound connections to the WSL VM are now blocked.")
	}
	return installInDistro(cmd, l, man, linuxBin)
}

// Replaced in tests.
var (
	linuxBinaryPin = wsl.LinuxBinary
	serviceWait    = 45 * time.Second
)

// installInDistro puts the Linux hobkeep into the distro and installs the
// service there, or updates it when the distro has another version.
func installInDistro(cmd *cobra.Command, l home.Layout, man *manifest.Manifest, linuxBin string) error {
	ctx, out := cmd.Context(), cmd.OutOrStdout()
	pin, pinned, err := linuxBinaryPin(runtime.GOARCH)
	if err != nil {
		return err
	}
	if !pinned {
		if linuxBin == "" {
			return errors.New("this hobkeep is not a release build, so it does not know its Linux binary; pass --linux-binary FILE")
		}
		// A development build trusts the file its user names.
		sum, size, err := fileSHA256(linuxBin)
		if err != nil {
			return err
		}
		pin = wsl.BinaryPin{File: "hobkeep-linux-" + runtime.GOARCH, SHA256: sum, Size: size}
	}
	// The right binary is not enough: an install that stopped halfway also
	// leaves it there, and running this again has to finish the job.
	if wsl.ServiceBinary(ctx, wslRunner) == pin.SHA256 && wsl.Ready(ctx, wslRunner, serviceWait) == nil {
		fmt.Fprintln(out, "The hobkeep service in the distro is up to date.")
		return nil
	}
	dir := filepath.Join(l.Root, "wsl")
	if err := privateDir(man, dir); err != nil {
		return err
	}
	staged := filepath.Join(dir, pin.File)
	err = man.Record(manifest.KindFile, staged, nil, func() error {
		if linuxBin != "" {
			return copyImage(linuxBin, staged, pin.Size)
		}
		return fetchAsset(ctx, out, l, dir, download.File{Name: pin.File, SHA256: pin.SHA256, Size: pin.Size}, "")
	})
	defer os.Remove(staged)
	if err != nil {
		return err
	}
	// The copy in the private folder is what is checked and used.
	if sum, _, err := fileSHA256(staged); err != nil {
		return err
	} else if sum != pin.SHA256 {
		return fmt.Errorf("%s: SHA-256 %s does not match the pin %s", linuxBin, sum, pin.SHA256)
	}
	fmt.Fprintln(out, "Installing the hobkeep service in the distro...")
	if err := wsl.InstallService(ctx, wslRunner, wslSession, staged, pin.SHA256, cmd.ErrOrStderr()); err != nil {
		return err
	}
	fmt.Fprintln(out, "The hobkeep service is installed. Start the stack with: hobkeep up")
	return nil
}

func fileSHA256(path string) (string, int64, error) {
	f, err := os.Open(path) // #nosec G304 -- a file the user named, or the copy in the private folder
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), n, err
}

// releaseHosts are the hosts a GitHub release download touches: the
// release URL, then its redirect to the asset store.
var releaseHosts = []string{"github.com", "release-assets.githubusercontent.com"}

// releaseBase is replaced in tests.
var releaseBase = "https://github.com/hobkeep/hobkeep/releases/download/"

// fetchImage downloads this release's WSL image into dir (the private
// hobkeep folder) and checks its size and hash against the pin.
func fetchImage(ctx context.Context, out io.Writer, l home.Layout, dir string, pin wsl.RootfsPin) error {
	return fetchAsset(ctx, out, l, dir, download.File{Name: pin.File, SHA256: pin.SHA256, Size: pin.Size}, ".tar.gz")
}

// fetchAsset downloads one file of this hobkeep's release.
func fetchAsset(ctx context.Context, out io.Writer, l home.Layout, dir string, f download.File, ext string) error {
	v := releaseVersion()
	if !releaseTag.MatchString(v) {
		return fmt.Errorf("this hobkeep (%s) is not a release build, so it has no release files to download; pass --image FILE and --linux-binary FILE", v)
	}
	log, err := egress.OpenLog(l.EgressLogs(), egress.SourceDownloader)
	if err != nil {
		return err
	}
	defer log.Close()
	fmt.Fprintf(out, "Downloading %s from the %s release...\n", f.Name, v)
	last := -1
	f.URL = releaseBase + v + "/" + f.Name
	_, err = download.Fetch(ctx, f, dir, download.Options{
		Allow: releaseHosts, Log: log, Extensions: []string{ext}, Client: releaseClient,
		Progress: func(done, total int64) {
			if pct := int(done * 100 / total); pct/10 != last/10 {
				last = pct
				fmt.Fprintf(out, "  %3d%%\n", pct)
			}
		},
	})
	return err
}

var (
	releaseTag = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$`)
	// releaseClient and releaseVersion are replaced in tests; a nil
	// client means the downloader's own.
	releaseClient  *http.Client
	releaseVersion = func() string { return buildinfo.Get().Version }
)

// copyImage copies at most size+1 bytes, so an oversized file is caught by
// the size check rather than filling the disk.
func copyImage(src, dst string, size int64) error {
	in, err := os.Open(src) // #nosec G304 -- the image the user named; verified against the pin before use
	if err != nil {
		return err
	}
	defer in.Close()
	_ = os.Remove(dst)                                                   // a copy left by an interrupted run
	o, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // #nosec G304 -- inside the private hobkeep folder
	if err != nil {
		return err
	}
	if _, err := io.Copy(o, io.LimitReader(in, size+1)); err != nil {
		_ = o.Close()
		return err
	}
	return o.Close()
}

// releaseLinuxBinary is the Linux hobkeep a release on macOS bakes into
// the containers: the file its pin names, downloaded from the same release
// into the private hobkeep folder and checked there. A copy that already
// matches is used as it is.
func releaseLinuxBinary(ctx context.Context, out io.Writer, l home.Layout, man *manifest.Manifest) (string, error) {
	pin, pinned, err := linuxBinaryPin(runtime.GOARCH)
	if err != nil {
		return "", err
	}
	if !pinned {
		return "", errors.New("this hobkeep is not a release build, so it does not know its Linux binary; pass --linux-binary FILE")
	}
	dir := filepath.Join(l.State, "linux")
	if err := privateDir(man, dir); err != nil {
		return "", err
	}
	path := filepath.Join(dir, pin.File)
	if sum, _, err := fileSHA256(path); err == nil && sum == pin.SHA256 {
		return path, nil
	}
	_ = os.Remove(path)
	if !man.Has(manifest.KindFile, path) {
		if err := man.Record(manifest.KindFile, path, nil, func() error { return nil }); err != nil {
			return "", err
		}
	}
	if err := fetchAsset(ctx, out, l, dir, download.File{Name: pin.File, SHA256: pin.SHA256, Size: pin.Size}, ""); err != nil {
		return "", err
	}
	if sum, _, err := fileSHA256(path); err != nil {
		return "", err
	} else if sum != pin.SHA256 {
		_ = os.Remove(path)
		return "", fmt.Errorf("%s: SHA-256 %s does not match the pin %s", path, sum, pin.SHA256)
	}
	return path, nil
}

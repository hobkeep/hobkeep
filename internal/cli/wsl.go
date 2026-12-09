package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"

	"github.com/spf13/cobra"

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

	var image string
	inst := &cobra.Command{
		Use:   "install --image FILE",
		Short: "Create the hobkeep WSL distro from the signed image (Windows)",
		Long: "Checks the image against the hash compiled into this hobkeep, imports it\n" +
			"as the WSL 2 distro \"hobkeep\" with its disk in the hobkeep folder, and\n" +
			"blocks inbound connections to the WSL VM (needs administrator; skipped\n" +
			"with a warning otherwise). Every step is recorded, so hobkeep uninstall\n" +
			"removes the distro and its disk and restores the firewall.\n\n" +
			"FILE is hobkeep-wsl-rootfs-<arch>.tar.gz from this hobkeep's release.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if hostOS != "windows" {
				return fmt.Errorf("the WSL distro is installed from Windows (this is %s)", hostOS)
			}
			if image == "" {
				return errors.New("--image is required: downloading the image from the release comes with the installer")
			}
			root, err := home.Default()
			if err != nil {
				return err
			}
			return installDistro(cmd, root, image)
		},
	}
	inst.Flags().StringVar(&image, "image", "", "the hobkeep WSL image tarball")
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
func installDistro(cmd *cobra.Command, root, image string) error {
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
			return nil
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
		return copyImage(image, staged, pin.Size)
	})
	if err != nil {
		return err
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
	return nil
}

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

package cli

import (
	"errors"
	"fmt"
	"os"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/hobkeep/hobkeep/internal/home"
	"github.com/hobkeep/hobkeep/internal/install"
	"github.com/hobkeep/hobkeep/internal/wsl"
)

// psRunner is replaced in tests.
var psRunner wsl.PowerShell = wsl.SystemPowerShell{}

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
	cmd.AddCommand(conf, check, fstab, fw)
	return cmd
}

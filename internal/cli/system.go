package cli

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"runtime"
	"time"

	"github.com/spf13/cobra"

	"github.com/hobkeep/hobkeep/internal/system"
)

func newSystemCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "system",
		Short: "Install or remove the hobkeep system service (Linux, needs sudo)",
		Long: "The system service runs hobkeep as a dedicated unprivileged user, " + system.User + ",\n" +
			"with its own rootless Docker. Your account talks to it through a socket as a\n" +
			"member of the " + system.Group + " group, so a compromised container or engine cannot\n" +
			"read your home directory, SSH keys, browser profile or cloud credentials.\n\n" +
			"Membership of the " + system.Group + " group means control of hobkeep (not of the\n" +
			"machine, unlike the docker group).",
	}
	cmd.AddCommand(newSystemInstallCmd(), newSystemUninstallCmd())
	return cmd
}

func linuxOnly() error {
	if runtime.GOOS != "linux" {
		return fmt.Errorf("the system service is Linux-only for now (this is %s)", runtime.GOOS)
	}
	return nil
}

func newSystemInstallCmd() *cobra.Command {
	var login string
	cmd := &cobra.Command{
		Use:   "install",
		Short: "Create the " + system.User + " user and start the engine as a system service",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := linuxOnly(); err != nil {
				return err
			}
			if login == "" {
				login = os.Getenv("SUDO_USER")
			}
			exe, err := os.Executable()
			if err != nil {
				return err
			}
			err = system.Install(cmd.Context(), system.Options{
				LoginUser:   login,
				Binary:      exe,
				Out:         cmd.ErrOrStderr(),
				WaitTimeout: 2 * time.Minute,
			})
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "\nThe hobkeep engine is running as %s.\n", system.User)
			fmt.Fprintf(out, "%s is now in the %s group. Log out and back in (or run `newgrp %s`) before using hobkeep.\n",
				login, system.Group, system.Group)
			return nil
		},
	}
	cmd.Flags().StringVar(&login, "login-user", "", "account to add to the "+system.Group+" group (default: $SUDO_USER)")
	return cmd
}

func newSystemUninstallCmd() *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "uninstall",
		Short: "Remove the stack, the " + system.User + " user and everything system install added",
		Long: "Removes the stack and the hobkeep directory as " + system.User + ", then reverses every\n" +
			"step of system install: services, linger, unit files, the binary copy, group\n" +
			"membership, subordinate ids, the user (and its home, " + system.HomeDir + ") and the group.\n" +
			"Downloaded models in " + system.HomeDir + " are deleted too.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := linuxOnly(); err != nil {
				return err
			}
			if !yes {
				if !isTerminal(cmd.InOrStdin()) {
					return errors.New("refusing to uninstall without confirmation: pass --yes")
				}
				if !confirm(cmd.ErrOrStderr(), bufio.NewReader(cmd.InOrStdin()),
					"Remove the hobkeep system service, its user and all its data, including models?") {
					return errors.New("cancelled")
				}
			}
			items, err := system.Uninstall(cmd.Context(), system.Options{Out: cmd.ErrOrStderr()})
			out := cmd.OutOrStdout()
			for _, it := range items {
				if it.Error != "" {
					fmt.Fprintf(out, "%-8s %-13s %s: %s\n", it.Result, it.Kind, it.ID, it.Error)
				} else {
					fmt.Fprintf(out, "%-8s %-13s %s\n", it.Result, it.Kind, it.ID)
				}
			}
			return err
		},
	}
	cmd.Flags().BoolVar(&yes, "yes", false, "do not ask for confirmation")
	return cmd
}

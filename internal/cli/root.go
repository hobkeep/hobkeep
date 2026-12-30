// Package cli wires the hobkeep command tree.
package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/hobkeep/hobkeep/internal/buildinfo"
	"github.com/hobkeep/hobkeep/internal/client"
	"github.com/hobkeep/hobkeep/internal/paths"
	"github.com/hobkeep/hobkeep/internal/tui"
)

type options struct {
	socket string
	info   buildinfo.Info
}

func (o *options) socketPath() (string, error) {
	if o.socket != "" {
		return o.socket, nil
	}
	return paths.SocketPath()
}

func (o *options) client() (*client.Client, error) {
	p, err := o.socketPath()
	if err != nil {
		return nil, err
	}
	return client.New(p), nil
}

// service returns a client for the system service's engine when hobkeep
// runs as one (Linux, after `hobkeep system install`), or when a socket is
// named with --socket or $HOBKEEP_SOCKET. Otherwise the stack commands run
// in this process, as the calling user.
func (o *options) service() (*client.Client, bool) {
	if o.socket == "" && os.Getenv(paths.EnvSocket) == "" {
		fi, err := os.Lstat(paths.SystemSocket)
		if err != nil || fi.Mode()&os.ModeSocket == 0 {
			return nil, false
		}
	}
	c, err := o.client()
	if err != nil {
		return nil, false
	}
	return c, true
}

// NewRootCmd builds the hobkeep command tree.
func NewRootCmd(info buildinfo.Info) *cobra.Command {
	o := &options{info: info}
	root := &cobra.Command{
		Use:   "hobkeep",
		Short: "Security-first, one-command local AI stack",
		Long: "hobkeep runs a private AI stack on your own PC.\n\n" +
			"Run without arguments in a terminal to open the dashboard.",
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !isTerminal(cmd.InOrStdin()) || !isTerminal(cmd.OutOrStdout()) {
				return cmd.Help()
			}
			c, err := o.client()
			if err != nil {
				return err
			}
			return tui.Run(cmd.Context(), o.info, c)
		},
	}
	root.PersistentFlags().StringVar(&o.socket, "socket", "",
		"path to the engine socket (default: per-user runtime dir; env "+paths.EnvSocket+")")

	root.AddCommand(newVersionCmd(o), newUpCmd(o), newDownCmd(o), newGameCmd(o), newStatusCmd(o), newLogsCmd(o), newUICmd(o), newHardwareCmd(o), newKeysCmd(o), newEgressCmd(o), newUninstallCmd(), newEngineCmd(o), newEdgeCmd(), newDNSCmd(), newSystemCmd(), newModelsCmd(o), newStorageCmd(o), newUpdateCmd(o), newWSLCmd(), newDoctorCmd(o), newNativeCmd())
	if hostOS == "windows" {
		forwardToDistro(root)
	}
	return root
}

// Execute runs the CLI and returns the process exit code.
func Execute() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cmd := NewRootCmd(buildinfo.Get())
	if err := cmd.ExecuteContext(ctx); err != nil {
		var code exitError
		if errors.As(err, &code) {
			return int(code)
		}
		if !errors.Is(err, context.Canceled) {
			fmt.Fprintln(os.Stderr, "hobkeep:", err)
		}
		return 1
	}
	return 0
}

func isTerminal(v any) bool {
	f, ok := v.(interface{ Fd() uintptr })
	if !ok {
		return false
	}
	return term.IsTerminal(int(f.Fd())) //nolint:gosec // file descriptors fit in int
}

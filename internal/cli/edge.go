package cli

import (
	"fmt"
	"log/slog"
	"os"

	"github.com/spf13/cobra"

	"github.com/hobkeep/hobkeep/internal/edge"
	"github.com/hobkeep/hobkeep/internal/stack"
)

func newEdgeCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:    "edge",
		Short:  "hobkeep-edge, the stack's only published port",
		Hidden: true, // runs inside the edge container; users don't call it
		Args:   cobra.NoArgs,
	}
	var config string
	serve := &cobra.Command{
		Use:   "serve --config FILE",
		Short: "Run hobkeep-edge",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := edge.LoadConfig(config)
			if err != nil {
				return err
			}
			log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
			srv, err := edge.New(cfg, log)
			if err != nil {
				return err
			}
			return srv.Run(cmd.Context())
		},
	}
	serve.Flags().StringVar(&config, "config", "/etc/hobkeep/edge.json", "edge config file")
	cmd.AddCommand(serve, &cobra.Command{
		Use:   "isolate",
		Short: "Delete the default routes of the edge's network namespace (runs in a helper that joins it)",
		Args:  cobra.NoArgs,
		RunE:  func(*cobra.Command, []string) error { return edge.Isolate() },
	}, &cobra.Command{
		Use:   "check-device RENDER-NODE",
		Short: "Open a GPU render node and close it (runs in a throwaway container as the runtime's user)",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			if !stack.RenderNodeOK(args[0]) {
				return fmt.Errorf("%q is not a render node", args[0])
			}
			f, err := os.OpenFile(args[0], os.O_RDWR, 0) // #nosec G304 -- a render node, checked above
			if err != nil {
				return err
			}
			return f.Close()
		},
	})
	return cmd
}

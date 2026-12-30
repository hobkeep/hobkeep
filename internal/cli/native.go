package cli

import (
	"encoding/json"

	"github.com/spf13/cobra"

	"github.com/hobkeep/hobkeep/internal/native"
)

// newNativeCmd holds what the native model runtime (macOS) needs from
// hobkeep's own binary.
func newNativeCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "native", Hidden: true, Args: cobra.NoArgs}
	cmd.AddCommand(&cobra.Command{
		Use:   "probe SECRET-FILE LOOPBACK-ADDR",
		Short: "Report what the sandbox lets through (runs inside it)",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(native.Probe(args[0], args[1]))
		},
	})
	cmd.AddCommand(nativeServeCmds()...)
	return cmd
}

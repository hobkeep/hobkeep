package cli

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/hobkeep/hobkeep/internal/engine"
)

func newEngineCmd(o *options) *cobra.Command {
	return &cobra.Command{
		Use:    "engine",
		Short:  "Run the hobkeep engine in the foreground",
		Long:   "Run the hobkeep engine in the foreground. Normally the engine is managed by `hobkeep up`.",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			path, err := o.socketPath()
			if err != nil {
				return err
			}
			ln, err := engine.ListenGroup(path, os.Getenv(engine.EnvSocketGroup))
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.ErrOrStderr(), "hobkeep engine %s listening on %s\n", o.info.Version, path)
			return engine.New(o.info).Serve(cmd.Context(), ln)
		},
	}
}

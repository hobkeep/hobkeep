package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"

	"github.com/hobkeep/hobkeep/internal/api"
	"github.com/hobkeep/hobkeep/internal/buildinfo"
)

const engineProbeTimeout = time.Second

type versionOutput struct {
	Client      buildinfo.Info       `json:"client"`
	Engine      *api.VersionResponse `json:"engine,omitempty"`
	EngineError string               `json:"engine_error,omitempty"`
}

func newVersionCmd(o *options) *cobra.Command {
	var asJSON, clientOnly bool
	cmd := &cobra.Command{
		Use:   "version",
		Short: "Print client and engine version information",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out := versionOutput{Client: o.info}
			if !clientOnly {
				out.Engine, out.EngineError = probeEngine(cmd.Context(), o)
			}
			if asJSON {
				enc := json.NewEncoder(cmd.OutOrStdout())
				enc.SetIndent("", "  ")
				return enc.Encode(out)
			}
			return printVersion(cmd.OutOrStdout(), out, clientOnly)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "output as JSON")
	cmd.Flags().BoolVar(&clientOnly, "client", false, "only show the client version; do not contact the engine")
	return cmd
}

func probeEngine(ctx context.Context, o *options) (*api.VersionResponse, string) {
	c, err := o.client()
	if err != nil {
		return nil, err.Error()
	}
	ctx, cancel := context.WithTimeout(ctx, engineProbeTimeout)
	defer cancel()
	v, err := c.Version(ctx)
	if err != nil {
		return nil, "not running"
	}
	return &v, ""
}

func printVersion(w io.Writer, out versionOutput, clientOnly bool) error {
	ci := out.Client
	_, err := fmt.Fprintf(w, "hobkeep %s\n", ci.Version)
	if err != nil {
		return err
	}
	rows := [][2]string{
		{"commit", orDash(ci.Commit) + dirty(ci.Modified)},
		{"built", orDash(ci.Date)},
		{"go", ci.GoVersion},
		{"platform", ci.Platform},
	}
	if !clientOnly {
		engine := out.EngineError
		if out.Engine != nil {
			engine = fmt.Sprintf("%s (api %s)", out.Engine.Engine.Version, out.Engine.APIVersion)
		}
		rows = append(rows, [2]string{"engine", engine})
	}
	for _, r := range rows {
		if _, err := fmt.Fprintf(w, "  %-9s %s\n", r[0]+":", r[1]); err != nil {
			return err
		}
	}
	return nil
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func dirty(modified bool) string {
	if modified {
		return " (modified)"
	}
	return ""
}

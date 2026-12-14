package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/hobkeep/hobkeep/internal/stack"
)

var logsEvery = 2 * time.Second // replaced in tests

func newLogsCmd(o *options) *cobra.Command {
	var lines int
	var since time.Duration
	var follow, asJSON bool
	cmd := &cobra.Command{
		Use:   "logs [service]",
		Short: "Show what the stack's services wrote to their logs",
		Long: "Show the last log lines of every service, or of one, such as edge,\n" +
			"llama-swap or open-webui (hobkeep status lists them). Docker keeps the\n" +
			"last 30 MB of each service, until hobkeep down.\n\n" +
			"Logs can hold file names, addresses and parts of what you wrote. Read\n" +
			"them before you share them.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if lines < 1 || lines > stack.MaxLogLines {
				return fmt.Errorf("--lines must be 1 to %d", stack.MaxLogLines)
			}
			q := stack.LogQuery{Lines: lines}
			if len(args) == 1 {
				q.Service = args[0]
			}
			if since > 0 {
				q.Since = time.Now().Add(-since)
			}
			last := map[string]time.Time{}
			enc := json.NewEncoder(cmd.OutOrStdout())
			for {
				got, err := readLogs(cmd.Context(), o, q)
				if err != nil {
					return err
				}
				for _, l := range got {
					if !l.Time.After(last[l.Service]) {
						continue
					}
					last[l.Service] = l.Time
					if asJSON {
						err = enc.Encode(l)
					} else {
						_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s %-10s %s\n", l.Time.Local().Format("2006-01-02 15:04:05"), strings.TrimPrefix(l.Service, "hobkeep-"), l.Text)
					}
					if err != nil {
						return err
					}
				}
				if !follow {
					return nil
				}
				// Look back a little: services' lines do not arrive in the
				// order of their times. last drops what was shown.
				q.Since, q.Lines = time.Now().Add(-5*logsEvery), stack.MaxLogLines
				select {
				case <-cmd.Context().Done():
					return nil
				case <-time.After(logsEvery):
				}
			}
		},
	}
	cmd.Flags().IntVarP(&lines, "lines", "n", 50, "last lines of each service")
	cmd.Flags().DurationVar(&since, "since", 0, "only lines from this long ago, such as 10m")
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "keep showing new lines")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON, one object a line")
	return cmd
}

func readLogs(ctx context.Context, o *options, q stack.LogQuery) ([]stack.LogLine, error) {
	if c, ok := o.service(); ok {
		return c.Logs(ctx, q)
	}
	d, err := stackDocker(ctx)
	if err != nil {
		return nil, err
	}
	return stack.Logs(ctx, d, q)
}

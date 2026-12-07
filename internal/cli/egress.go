package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/hobkeep/hobkeep/internal/client"
	"github.com/hobkeep/hobkeep/internal/dnsguard"
	"github.com/hobkeep/hobkeep/internal/egress"
	"github.com/hobkeep/hobkeep/internal/home"
)

// egressDir is replaced in tests.
var egressDir = func() (string, error) {
	dir, err := home.Default()
	if err != nil {
		return "", err
	}
	return home.At(dir).EgressLogs(), nil
}

func newEgressCmd(o *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "egress",
		Short: "See every outbound attempt from the stack",
		Args:  cobra.NoArgs,
	}
	var (
		all    bool
		since  time.Duration
		asJSON bool
		follow bool
	)
	watch := &cobra.Command{
		Use:   "watch",
		Short: "Stream outbound attempts (denied only, unless --all)",
		Long: "Show egress events as they happen: DNS queries from containers, model\n" +
			"downloads, and the decision taken for each. Containers have no route to\n" +
			"the internet, so in normal use this stays empty; anything denied here is\n" +
			"something in the stack trying to reach out.\n\n" +
			"Known gap: a connection to a hard-coded IP address fails inside the\n" +
			"container without any DNS query, so it does not appear here.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out := cmd.OutOrStdout()
			emit := func(e egress.Event) error { return printEvent(out, e, asJSON) }
			// Under the service the logs are the engine's, readable only
			// by it: ask it for them.
			if c, ok := o.service(); ok {
				if follow && !asJSON {
					fmt.Fprintln(cmd.ErrOrStderr(), "Watching the engine's egress log (Ctrl-C to stop)")
				}
				return c.Egress(cmd.Context(), client.EgressQuery{All: all, Since: since, Follow: follow}, emit)
			}
			dir, err := egressDir()
			if err != nil {
				return err
			}
			f := egress.Filter{DeniedOnly: !all}
			if since > 0 {
				f.Since = time.Now().Add(-since)
			}
			r := egress.NewReader(dir, f)
			if !follow {
				evs, err := r.Poll()
				for _, e := range evs {
					if perr := emit(e); perr != nil {
						return perr
					}
				}
				return err
			}
			if !asJSON {
				fmt.Fprintf(cmd.ErrOrStderr(), "Watching %s (Ctrl-C to stop)\n", dir)
			}
			return r.Follow(cmd.Context(), emit)
		},
	}
	wf := watch.Flags()
	wf.BoolVar(&all, "all", false, "include allowed events")
	wf.DurationVar(&since, "since", time.Hour, "show events from this long ago (0 for all kept)")
	wf.BoolVar(&asJSON, "json", false, "print JSON lines")
	wf.BoolVarP(&follow, "follow", "f", true, "keep watching for new events")
	cmd.AddCommand(watch)
	return cmd
}

func printEvent(w io.Writer, e egress.Event, asJSON bool) error {
	if asJSON {
		b, err := json.Marshal(e)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(w, "%s\n", b)
		return err
	}
	dest := egress.Printable(e.Dest)
	if e.QType != "" {
		dest += " " + egress.Printable(e.QType)
	}
	if e.Port != 0 {
		dest += fmt.Sprintf(":%d", e.Port)
	}
	line := fmt.Sprintf("%s  %-7s %-10s %-24s %s  [%s]",
		e.Time.Local().Format("15:04:05"), egress.Printable(e.Decision), egress.Printable(e.Source),
		egress.Printable(e.Client), dest, egress.Printable(e.Rule))
	if e.Count > 1 {
		line += fmt.Sprintf(" x%d", e.Count)
	}
	if e.Bytes > 0 {
		line += fmt.Sprintf(" %d bytes", e.Bytes)
	}
	if e.Note != "" {
		line += "  " + egress.Printable(e.Note)
	}
	_, err := fmt.Fprintln(w, line)
	return err
}

func newDNSCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:    "dns",
		Short:  "hobkeep-dns, the stack's logging resolver",
		Hidden: true, // runs inside its container
		Args:   cobra.NoArgs,
	}
	var config string
	serve := &cobra.Command{
		Use:   "serve --config FILE",
		Short: "Run hobkeep-dns",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := dnsguard.LoadConfig(config)
			if err != nil {
				return err
			}
			s, err := dnsguard.New(cfg, slog.New(slog.NewJSONHandler(os.Stdout, nil)))
			if err != nil {
				return err
			}
			return s.Serve(cmd.Context())
		},
	}
	serve.Flags().StringVar(&config, "config", "/etc/hobkeep/dns.json", "dns config file")
	cmd.AddCommand(serve)
	return cmd
}

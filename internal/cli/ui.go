package cli

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/spf13/cobra"

	"github.com/hobkeep/hobkeep/internal/engine"
	"github.com/hobkeep/hobkeep/internal/webui"
)

func newUICmd(o *options) *cobra.Command {
	var port int
	cmd := &cobra.Command{
		Use:   "ui",
		Short: "Open hobkeep's web dashboard in your browser",
		Long: "Serve a web page on this computer only, with the stack's state, game\n" +
			"mode, models, security check, blocked connections and logs. It works\n" +
			"until you press Ctrl-C.\n\n" +
			"The link it prints works once, for one browser tab. Anyone who opens it\n" +
			"first can see this page, so do not share it.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var h http.Handler
			if c, ok := o.service(); ok {
				h = c.Proxy()
			} else {
				h = engine.New(o.info).Handler()
			}
			ln, err := (&net.ListenConfig{}).Listen(cmd.Context(), "tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
			if err != nil {
				return err
			}
			ui := webui.New(ln.Addr().String(), h)
			srv := &http.Server{Handler: ui, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: time.Minute, MaxHeaderBytes: 16 << 10}
			fmt.Fprintf(cmd.OutOrStdout(), "Open this link in your browser. It works once, within 5 minutes:\n\n  %s\n\nCtrl-C stops the page. The stack keeps running.\n", ui.Link())
			done := make(chan error, 1)
			go func() { done <- srv.Serve(ln) }()
			select {
			case err = <-done:
			case <-cmd.Context().Done():
				ctx, cancel := context.WithTimeout(context.WithoutCancel(cmd.Context()), 2*time.Second)
				defer cancel()
				_ = srv.Shutdown(ctx)
				err = <-done
			}
			if errors.Is(err, http.ErrServerClosed) {
				return nil
			}
			return err
		},
	}
	cmd.Flags().IntVar(&port, "port", 0, "port on 127.0.0.1 (default: any free one)")
	return cmd
}

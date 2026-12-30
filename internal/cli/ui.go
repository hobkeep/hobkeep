package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/spf13/cobra"

	"github.com/hobkeep/hobkeep/internal/chats"
	"github.com/hobkeep/hobkeep/internal/engine"
	"github.com/hobkeep/hobkeep/internal/webui"
)

func newUICmd(o *options) *cobra.Command {
	var (
		port   int
		noOpen bool
	)
	cmd := &cobra.Command{
		Use:   "ui",
		Short: "Open hobkeep's web dashboard in your browser",
		Long: "Serve a web page on this computer only, with a chat, the stack's state,\n" +
			"game mode, models, security check, blocked connections and logs. It works\n" +
			"until you press Ctrl-C.\n\n" +
			"The link it prints works once, for one browser tab. Anyone who opens it\n" +
			"first can see this page, so do not share it.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if noOpen {
				return serveDashboard(cmd.Context(), o, port, cmd.OutOrStdout(), "", "")
			}
			return serveDashboard(cmd.Context(), o, port, cmd.OutOrStdout(), browserOpener(isTerminal(cmd.OutOrStdout()), os.Getenv), "")
		},
	}
	cmd.Flags().IntVar(&port, "port", 0, "port on 127.0.0.1 (default: any free one)")
	cmd.Flags().BoolVar(&noOpen, "no-open", false, "print the link instead of opening it (also: "+EnvNoBrowser+"=1)")
	return cmd
}

// serveDashboard serves the web dashboard on 127.0.0.1 until ctx ends. With
// an opener it opens the one-time link in the browser; without, it prints
// the link. view is the part of the page to show first, or "".
func serveDashboard(ctx context.Context, o *options, port int, w io.Writer, opener, view string) error {
	var h http.Handler
	if c, ok := o.service(); ok {
		h = c.Proxy()
	} else {
		h = engine.New(o.info).Handler()
	}
	dir, err := chats.Dir()
	if err != nil {
		return err
	}
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return err
	}
	ui := webui.New(ln.Addr().String(), h, chats.At(dir))
	link := ui.Link()
	if view != "" {
		link += "/" + view
	}
	srv := &http.Server{Handler: ui, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: time.Minute, MaxHeaderBytes: 16 << 10}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	opened := false
	if opener != "" {
		if err := openPage(ctx, opener, link, true); err == nil {
			opened = true
			fmt.Fprintln(w, "hobkeep is open in your browser.\nCtrl-C closes it. The stack keeps running.")
		}
	}
	if !opened {
		fmt.Fprintf(w, "Open this link in your browser. It works once, within 5 minutes:\n\n  %s\n\nCtrl-C stops the page. The stack keeps running.\n", link)
	}
	select {
	case err = <-done:
	case <-ctx.Done():
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
		err = <-done
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

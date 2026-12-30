//go:build darwin

package cli

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/hobkeep/hobkeep/internal/dockercli"
	"github.com/hobkeep/hobkeep/internal/download"
	"github.com/hobkeep/hobkeep/internal/edge"
	"github.com/hobkeep/hobkeep/internal/egress"
	"github.com/hobkeep/hobkeep/internal/home"
	"github.com/hobkeep/hobkeep/internal/native"
	"github.com/hobkeep/hobkeep/internal/secrets"
	"github.com/hobkeep/hobkeep/internal/stack"
	"github.com/hobkeep/hobkeep/internal/storage"
)

func nativeServeCmds() []*cobra.Command {
	var root string
	serve := &cobra.Command{
		Use:   "serve",
		Short: "Run the model runtime and its link to hobkeep-edge (the LaunchAgent runs this)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGTERM, os.Interrupt)
			defer stop()
			return nativeServe(ctx, root)
		},
	}
	serve.Flags().StringVar(&root, "root", "", "the hobkeep directory")
	_ = serve.MarkFlagRequired("root")
	return []*cobra.Command{serve}
}

func nativeServe(ctx context.Context, root string) error {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	l := home.At(root)
	nc, err := stack.ReadNative(l)
	if err != nil {
		return err
	}
	st, err := secrets.Open(l)
	if err != nil {
		return err
	}
	key, err := st.Read(secrets.UpstreamKey)
	if err != nil {
		return err
	}
	tok, err := st.Read(secrets.EdgeLinkToken)
	if err != nil {
		return err
	}
	modelsDir, err := storage.ModelsDir(root)
	if err != nil {
		return err
	}
	state := filepath.Join(l.State, "native")
	if err := os.MkdirAll(state, 0o700); err != nil {
		return err
	}
	pins, err := native.Pins()
	if err != nil {
		return err
	}
	elog, err := egress.OpenLog(l.EgressLogs(), egress.SourceDownloader)
	if err != nil {
		return err
	}
	log.Info("checking the model runtime's programs")
	progs, err := native.Install(ctx, filepath.Join(state, "programs"), pins, download.Options{Log: elog})
	_ = elog.Close()
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	d, err := dockercli.Find(ctx)
	if err != nil {
		return err
	}
	var models []native.Model
	for _, m := range nc.Models {
		models = append(models, native.Model{Name: m.Name, File: m.File, Context: m.Context})
	}
	sup := &native.Supervisor{
		Programs: progs, Models: models, ModelDir: modelsDir, State: state,
		Port: nc.RuntimePort, Key: key,
		Probe: exe, ProbeArgs: []string{"native", "probe"}, Secrets: l.Secrets,
		Edge:      fmt.Sprintf("127.0.0.1:%d", nc.EdgePort),
		EdgeHost:  fmt.Sprintf("%s.%s:%d", edge.SubAdmin, edge.DefaultDomain, nc.EdgePort),
		LinkToken: tok,
		Isolate:   func(ctx context.Context) error { return stack.IsolateEdge(ctx, d, nc.Image) },
		Log:       log,
	}
	return sup.Run(ctx)
}

// startNative is stack.Options.StartNative on a Mac.
func startNative(root string) func(context.Context) error {
	return func(ctx context.Context) error {
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		if exe, err = filepath.EvalSymlinks(exe); err != nil {
			return err
		}
		return native.StartAgent(ctx, exe, root, filepath.Join(home.At(root).Logs, "native.log"))
	}
}

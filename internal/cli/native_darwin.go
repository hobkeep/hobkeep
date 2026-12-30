//go:build darwin

package cli

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/hobkeep/hobkeep/internal/dockercli"
	"github.com/hobkeep/hobkeep/internal/doctor"
	"github.com/hobkeep/hobkeep/internal/download"
	"github.com/hobkeep/hobkeep/internal/edge"
	"github.com/hobkeep/hobkeep/internal/egress"
	"github.com/hobkeep/hobkeep/internal/game"
	"github.com/hobkeep/hobkeep/internal/home"
	"github.com/hobkeep/hobkeep/internal/native"
	"github.com/hobkeep/hobkeep/internal/secrets"
	"github.com/hobkeep/hobkeep/internal/stack"
	"github.com/hobkeep/hobkeep/internal/storage"
	"github.com/hobkeep/hobkeep/internal/uninstall"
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
	// The game watcher below reaches the stack like the CLI does.
	if err := os.Setenv(home.EnvHome, root); err != nil {
		return err
	}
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
		// A pause record that cannot be read counts as on: the GPU may be
		// meant to be free.
		Paused: func() bool { p, err := stack.Paused(root); return err != nil || p != nil },
		Log:    log,
	}
	// On a Mac this service is always running, so it also follows the
	// games named with hobkeep game add.
	go watchGames(ctx, log)
	return sup.Run(ctx)
}

func watchGames(ctx context.Context, log *slog.Logger) {
	w := &game.Watcher{Control: cliControl{&options{}}, Processes: game.Processes, Log: func(f string, a ...any) {
		log.Info("game mode: " + fmt.Sprintf(f, a...))
	}}
	for {
		if err := w.Run(ctx); err != nil && ctx.Err() == nil {
			log.Warn("game watcher stopped; starting it again", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(10 * time.Second):
		}
	}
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

// nativeDoctor adds the native runtime's checks when this Mac runs one.
func nativeDoctor(env *doctor.Env, root string) {
	l := home.At(root)
	nc, err := stack.ReadNative(l)
	if err != nil {
		return
	}
	env.Native = true
	env.NativeChecks = func(ctx context.Context) []doctor.Result {
		return []doctor.Result{nativeAgentCheck(ctx), nativeSandboxCheck(ctx, l), nativeLoopbackCheck(nc.RuntimePort)}
	}
}

func nativeAgentCheck(ctx context.Context) doctor.Result {
	r := doctor.Result{ID: "native-agent", Title: "the model runtime's service is running"}
	switch st := native.AgentState(ctx); st {
	case "running":
		r.Status, r.Detail = doctor.Pass, "LaunchAgent "+native.AgentLabel
	case "":
		r.Status, r.Detail, r.Fix = doctor.Fail, "LaunchAgent "+native.AgentLabel+" is not loaded", "run hobkeep up"
	default:
		r.Status, r.Detail, r.Fix = doctor.Warn, "LaunchAgent "+native.AgentLabel+" is "+st, "see the end of the native.log in hobkeep's logs folder"
	}
	return r
}

// nativeSandboxCheck runs the sandbox self-test with the profile the
// runtime uses: no internet, no names, no secret file; loopback only.
func nativeSandboxCheck(ctx context.Context, l home.Layout) doctor.Result {
	r := doctor.Result{ID: "native-sandbox", Title: "the model runtime is sandboxed"}
	prof, err := os.ReadFile(filepath.Join(l.State, "native", "runtime.sb")) // #nosec G304 -- fixed name in hobkeep's own folder
	if err != nil {
		r.Status, r.Detail, r.Fix = doctor.Fail, "no sandbox profile: "+err.Error(), "run hobkeep up"
		return r
	}
	exe, err := os.Executable()
	if err == nil {
		err = native.SelfTest(ctx, string(prof), exe, l.Secrets, "native", "probe")
	}
	if err != nil {
		r.Status, r.Detail, r.Fix = doctor.Fail, err.Error(), "stop the stack (hobkeep down) and report this"
		return r
	}
	r.Status, r.Detail = doctor.Pass, "self-test: internet, name lookups and hobkeep's secrets blocked; loopback only"
	return r
}

// nativeLoopbackCheck tries the runtime's port on every address of this
// Mac that is not loopback.
func nativeLoopbackCheck(port int) doctor.Result {
	r := doctor.Result{ID: "native-loopback", Title: "the model runtime listens on loopback only"}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		r.Status, r.Detail = doctor.Warn, err.Error()
		return r
	}
	var open []string
	tried := 0
	for _, a := range addrs {
		ip, _, err := net.ParseCIDR(a.String())
		if err != nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
			continue
		}
		tried++
		addr := net.JoinHostPort(ip.String(), strconv.Itoa(port))
		if c, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
			_ = c.Close()
			open = append(open, addr)
		}
	}
	if len(open) > 0 {
		r.Status, r.Detail, r.Fix = doctor.Fail, "reachable at "+strings.Join(open, ", "), "stop the stack (hobkeep down) and report this"
		return r
	}
	r.Status, r.Detail = doctor.Pass, fmt.Sprintf("port %d refused on this Mac's %d other address(es)", port, tried)
	return r
}

func nativeAgent() uninstall.Agent { return native.Agent{} }

// stopNative stops the native runtime's LaunchAgent, if there is one;
// hobkeep up starts it again.
func stopNative(ctx context.Context) error {
	if !(native.Agent{}).Installed(ctx) {
		return nil
	}
	return native.StopAgent(ctx)
}

// nativeStatus is the native runtime's row in hobkeep status.
func nativeStatus(ctx context.Context) (stack.ServiceStatus, bool) {
	root, err := home.Default()
	if err != nil {
		return stack.ServiceStatus{}, false
	}
	nc, err := stack.ReadNative(home.At(root))
	if err != nil {
		return stack.ServiceStatus{}, false
	}
	r := stack.ServiceStatus{Service: "hobkeep-models", State: native.AgentState(ctx), Image: "llama-swap on this Mac (sandboxed)",
		Ports: fmt.Sprintf("127.0.0.1:%d", nc.RuntimePort)}
	if r.State == "" {
		r.State = "stopped"
	}
	return r, true
}

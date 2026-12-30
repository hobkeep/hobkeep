//go:build !windows

package native

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/hobkeep/hobkeep/internal/link"
)

// Supervisor keeps the native runtime and its link to hobkeep-edge up.
type Supervisor struct {
	Programs map[string]string // from Install
	Models   []Model
	ModelDir string
	State    string // a private folder for config, profile, temp and log
	Port     int    // the runtime's port on 127.0.0.1
	Key      string // the upstream key
	// Probe is hobkeep's own binary, run inside the sandbox before each
	// start; ProbeArgs are its arguments before the probe's own.
	Probe     string
	ProbeArgs []string
	Secrets   string // a folder the sandbox must not read; the self-test puts its file there

	// Edge, EdgeHost and LinkToken say where the link connects: the edge's
	// published address, its admin host name with port, and the token.
	Edge, EdgeHost, LinkToken string
	// Isolate closes hobkeep-edge's way out; it runs when the edge says
	// that it has one (after a container restart).
	Isolate func(context.Context) error
	// Paused reports game mode: while it is true the runtime is stopped,
	// so its models free the GPU and memory. Checked every PausePoll.
	Paused func() bool
	Log    *slog.Logger
}

// PausePoll is how often the supervisor checks for game mode.
var PausePoll = time.Second

func (s *Supervisor) paused() bool { return s.Paused != nil && s.Paused() }

// waitUnpaused returns once game mode is off, or false when ctx ends.
func (s *Supervisor) waitUnpaused(ctx context.Context) bool {
	if !s.paused() {
		return true
	}
	s.Log.Info("game mode is on; the model runtime stays stopped")
	t := time.NewTicker(PausePoll)
	defer t.Stop()
	for s.paused() {
		select {
		case <-ctx.Done():
			return false
		case <-t.C:
		}
	}
	s.Log.Info("game mode is off; starting the model runtime")
	return true
}

// Run starts everything and keeps it running until ctx ends.
func (s *Supervisor) Run(ctx context.Context) error {
	rt, err := s.prepare(ctx)
	if err != nil {
		return err
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	isolate := make(chan struct{}, 1)
	l := &link.Client{Edge: s.Edge, Host: s.EdgeHost, Token: s.LinkToken, Runtime: fmt.Sprintf("127.0.0.1:%d", s.Port), Log: s.Log}
	l.NotOffline = func() {
		select {
		case isolate <- struct{}{}:
		default:
		}
	}
	wg.Go(func() { _ = l.Run(ctx) })
	wg.Go(func() { s.isolateLoop(ctx, isolate) })

	wait := time.Second
	for {
		if !s.waitUnpaused(ctx) {
			return nil
		}
		started := time.Now()
		if err := s.selfTest(ctx); err != nil {
			return err // a sandbox that does not hold is not retried
		}
		p, err := rt.Start(ctx)
		if err == nil {
			s.Log.Info("model runtime started", "port", s.Port)
			if stop := s.watch(ctx, p); stop {
				return nil
			}
			if s.paused() {
				continue // stopped for game mode: not a crash
			}
		} else {
			s.Log.Warn("model runtime did not start", "err", err)
		}
		if time.Since(started) > time.Minute {
			wait = time.Second
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
		wait = min(2*wait, time.Minute)
	}
}

// isolateLoop runs Isolate when asked, at most every ten seconds.
func (s *Supervisor) isolateLoop(ctx context.Context, ask <-chan struct{}) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-ask:
		}
		if s.Isolate != nil {
			if err := s.Isolate(ctx); err != nil {
				s.Log.Error("could not close hobkeep-edge's way out; it keeps refusing requests", "err", err)
			} else {
				s.Log.Info("closed hobkeep-edge's way out")
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(10 * time.Second):
		}
	}
}

func (s *Supervisor) selfTest(ctx context.Context) error {
	b, err := os.ReadFile(filepath.Join(s.State, "runtime.sb")) // #nosec G304 -- written by prepare
	if err != nil {
		return err
	}
	if err := SelfTest(ctx, string(b), s.Probe, s.Secrets, s.ProbeArgs...); err != nil {
		s.Log.Error("refusing to start the model runtime", "err", err)
		return err
	}
	return nil
}

// prepare writes the config and the sandbox profile.
func (s *Supervisor) prepare(ctx context.Context) (Runtime, error) {
	swap, cpp := s.Programs["llama-swap"], s.Programs["llama.cpp"]
	if swap == "" || cpp == "" {
		return Runtime{}, fmt.Errorf("native runtime is not installed")
	}
	pins := map[string]string{}
	for _, p := range darwinArm64 {
		pins[p.Name] = p.Exec
	}
	tmp := filepath.Join(s.State, "tmp")
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return Runtime{}, err
	}
	cfgPath := filepath.Join(s.State, "runtime.yaml")
	cfg, err := Config(filepath.Join(cpp, filepath.FromSlash(pins["llama.cpp"])), s.ModelDir, s.Models)
	if err != nil {
		return Runtime{}, err
	}
	if err := os.WriteFile(cfgPath, cfg, 0o600); err != nil {
		return Runtime{}, err
	}
	cache, err := UserCacheDir(ctx)
	if err != nil {
		return Runtime{}, err
	}
	prof, err := Profile(Paths{Programs: []string{swap, cpp}, Models: s.ModelDir, Config: cfgPath, Cache: cache, Temp: tmp})
	if err != nil {
		return Runtime{}, err
	}
	profPath := filepath.Join(s.State, "runtime.sb")
	if err := os.WriteFile(profPath, []byte(prof), 0o600); err != nil {
		return Runtime{}, err
	}
	logf, err := os.OpenFile(filepath.Join(s.State, "runtime.log"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600) // #nosec G304 -- fixed name in the private state folder
	if err != nil {
		return Runtime{}, err
	}
	return Runtime{Swap: filepath.Join(swap, pins["llama-swap"]), Profile: profPath, Config: cfgPath, Port: s.Port, Key: s.Key, Temp: tmp, Log: logf}, nil
}

// watch waits for the runtime to exit, ctx to end (true) or game mode to
// start, in which case it stops the runtime.
func (s *Supervisor) watch(ctx context.Context, p *Proc) bool {
	t := time.NewTicker(PausePoll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			p.Stop()
			return true
		case <-p.Done():
			s.Log.Warn("model runtime exited; restarting")
			return false
		case <-t.C:
			if s.paused() {
				s.Log.Info("game mode is on; stopping the model runtime")
				p.Stop()
				return false
			}
		}
	}
}

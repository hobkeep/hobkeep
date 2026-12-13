package stack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/hobkeep/hobkeep/internal/home"
)

// Pause is the record of game mode being on. While it exists the model
// runtime is stopped and the edge refuses model requests.
type Pause struct {
	Reason string    `json:"reason,omitempty"` // such as the game's process name
	Since  time.Time `json:"since"`
	// Auto is true when a watcher turned it on because a game started.
	Auto bool `json:"auto,omitempty"`
}

// ErrPaused means game mode is on.
var ErrPaused = errors.New("game mode is on")

// Paused returns the pause record, or nil when game mode is off. A record
// that cannot be read is an error: it may mean the GPU is meant to be free.
func Paused(root string) (*Pause, error) {
	p := home.At(root).EdgePause()
	b, err := os.ReadFile(p) // #nosec G304 -- our own state dir
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out Pause
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("%s: %w (hobkeep game off removes it)", p, err)
	}
	return &out, nil
}

// StartPause turns game mode on. It stops the model runtime rather than
// unloading its models: an unloaded model comes back with the next request,
// and Open WebUI reaches the runtime without passing the edge. Docker does
// not restart a container that was stopped this way, even after a reboot.
func StartPause(ctx context.Context, d Docker, root, reason string, auto bool) (*Pause, error) {
	l := home.At(root)
	// A second start keeps the first record, but stops the runtime again
	// in case the first attempt did not finish.
	p, err := Paused(root)
	if err != nil || p == nil {
		p = &Pause{Reason: reason, Since: time.Now().UTC(), Auto: auto}
		if err := writePause(l, *p); err != nil {
			return nil, err
		}
	}
	// The record is first, so requests are refused with the reason while
	// the runtime stops. It stays when stopping fails: the caller retries.
	state, err := runtimeState(ctx, d)
	if err != nil {
		return nil, err
	}
	if state == "" || state == "exited" || state == "created" {
		return p, nil
	}
	if _, err := d.Run(ctx, time.Minute, "stop", "-t", "5", ServiceRuntime); err != nil {
		return nil, fmt.Errorf("stopping the model runtime: %w", err)
	}
	return p, nil
}

// EndPause turns game mode off and starts the runtime again, if the stack
// is up. Models load with the next request.
func EndPause(ctx context.Context, d Docker, root string) error {
	p := home.At(root).EdgePause()
	if _, err := os.Lstat(p); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	state, err := runtimeState(ctx, d)
	if err != nil {
		return err
	}
	if state != "" && state != "running" {
		if _, err := d.Run(ctx, time.Minute, "start", ServiceRuntime); err != nil {
			return fmt.Errorf("starting the model runtime: %w", err)
		}
	}
	return os.Remove(p)
}

// runtimeState is the state of hobkeep's own runtime container, "" when
// there is none.
func runtimeState(ctx context.Context, d Docker) (string, error) {
	rows, err := Status(ctx, d)
	if err != nil {
		return "", err
	}
	i := slices.IndexFunc(rows, func(s ServiceStatus) bool { return s.Service == ServiceRuntime })
	if i < 0 {
		return "", nil
	}
	return rows[i].State, nil
}

func writePause(l home.Layout, p Pause) error {
	if _, err := os.Stat(l.EdgeDir()); err != nil {
		return errors.New("hobkeep is not set up yet: run hobkeep up first")
	}
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	tmp := filepath.Join(l.EdgeDir(), ".paused.json.tmp")
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, l.EdgePause())
}

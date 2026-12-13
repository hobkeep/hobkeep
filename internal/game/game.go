// Package game notices when one of the user's games runs and switches game
// mode on and off.
//
// The watcher runs as the user, not in the engine: the engine's sandbox
// hides other users' processes, and on Windows it lives in WSL, which does
// not see Windows processes at all. All the watcher can do is turn game mode
// on and off.
package game

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/hobkeep/hobkeep/internal/home"
)

const (
	maxName  = 64
	maxGames = 100
)

type file struct {
	Games []string `json:"games"`
}

func listPath(root string) string { return filepath.Join(home.At(root).Config, "game.json") }

// Games returns the process names to watch for.
func Games(root string) ([]string, error) {
	b, err := os.ReadFile(listPath(root)) // #nosec G304 -- our own config dir
	if errors.Is(err, fs.ErrNotExist) {
		return []string{}, nil
	}
	if err != nil {
		return nil, err
	}
	var f file
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("%s: %w", listPath(root), err)
	}
	if f.Games == nil {
		f.Games = []string{}
	}
	return f.Games, nil
}

// Add adds a process name, such as cs2.exe, to the list.
func Add(root, name string) ([]string, error) {
	if err := checkName(name); err != nil {
		return nil, err
	}
	games, err := Games(root)
	if err != nil || index(games, name) >= 0 {
		return games, err
	}
	if len(games) >= maxGames {
		return nil, fmt.Errorf("at most %d games", maxGames)
	}
	games = append(games, name)
	return games, save(root, games)
}

// Remove removes a name from the list.
func Remove(root, name string) ([]string, error) {
	games, err := Games(root)
	if err != nil {
		return nil, err
	}
	i := index(games, name)
	if i < 0 {
		return nil, fmt.Errorf("%q is not in the list", name)
	}
	games = slices.Delete(games, i, i+1)
	return games, save(root, games)
}

func save(root string, games []string) error {
	if _, err := os.Stat(home.At(root).Config); err != nil {
		return errors.New("hobkeep is not set up yet: run hobkeep up first")
	}
	b, err := json.MarshalIndent(file{Games: games}, "", "  ")
	if err != nil {
		return err
	}
	p := listPath(root)
	if err := os.WriteFile(p+".tmp", append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(p+".tmp", p)
}

func checkName(name string) error {
	switch {
	case name == "" || len(name) > maxName:
		return fmt.Errorf("a game's name has 1 to %d bytes", maxName)
	case strings.ContainsAny(name, `/\`):
		return errors.New("give the program's file name, such as cs2.exe, not its path")
	case strings.TrimSpace(name) != name || strings.ContainsFunc(name, func(r rune) bool { return !unicode.IsPrint(r) }):
		return errors.New("a game's name is printable text without spaces around it")
	}
	return nil
}

func index(games []string, name string) int {
	return slices.IndexFunc(games, func(g string) bool { return strings.EqualFold(g, name) })
}

// State is what the watcher needs to know about game mode.
type State struct {
	Paused bool
	Auto   bool // turned on by a watcher
	Games  []string
}

// Control turns game mode on and off.
type Control interface {
	State(context.Context) (State, error)
	Pause(ctx context.Context, name string) error
	Resume(context.Context) error
}

// ErrGone ends a watch: there is no stack left to control.
var ErrGone = errors.New("hobkeep is not running")

const (
	// Every is the time between two looks at the process list.
	Every = 3 * time.Second
	// refresh is how often the list of games is read again.
	refresh = time.Minute
	// grace is how long a game must be gone before its end counts. Some
	// games restart themselves once.
	grace = 10 * time.Second
)

// Watcher switches game mode by what runs.
type Watcher struct {
	Control   Control
	Processes func() ([]string, error) // names of the running programs
	Log       func(format string, a ...any)
	// StopWhenEmpty ends the watch when the list has no games.
	StopWhenEmpty bool

	games    []string
	read     time.Time // when games was read
	playing  bool
	lastSeen time.Time
}

// Run watches until ctx ends, Control reports ErrGone, or the list is empty
// with StopWhenEmpty.
func (w *Watcher) Run(ctx context.Context) error {
	t := time.NewTicker(Every)
	defer t.Stop()
	for {
		done, err := w.tick(ctx, time.Now())
		if errors.Is(err, ErrGone) || done {
			return nil
		}
		if err != nil && ctx.Err() == nil {
			w.Log("%v", err) // tried again at the next tick
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

func (w *Watcher) tick(ctx context.Context, now time.Time) (done bool, err error) {
	// Nothing is asked while a game runs, so nothing disturbs it.
	if !w.playing && (w.read.IsZero() || now.Sub(w.read) >= refresh) {
		st, err := w.Control.State(ctx)
		if err != nil {
			return false, err
		}
		w.games, w.read = st.Games, now
		if st.Paused && st.Auto {
			// Left by a watcher that ended during a game. If the game
			// is gone too, game mode ends after the grace time.
			w.playing, w.lastSeen = true, now
		} else if len(w.games) == 0 && w.StopWhenEmpty {
			return true, nil
		}
	}
	if len(w.games) == 0 && !w.playing {
		return false, nil
	}
	procs, err := w.Processes()
	if err != nil {
		return false, err
	}
	found := ""
	for _, p := range procs {
		if i := index(w.games, p); i >= 0 {
			found = w.games[i]
			break
		}
	}
	switch {
	case found != "" && w.playing:
		// Also when the user turned game mode off during the game: that
		// holds until the game ends.
		w.lastSeen = now
	case found != "":
		st, err := w.Control.State(ctx)
		if err != nil {
			return false, err
		}
		if !st.Paused {
			if err := w.Control.Pause(ctx, found); err != nil {
				return false, err
			}
			w.Log("%s is running: game mode on", found)
		}
		w.playing, w.lastSeen = true, now
	case w.playing && now.Sub(w.lastSeen) >= grace:
		st, err := w.Control.State(ctx)
		if err != nil {
			return false, err
		}
		// Game mode the user turned on stays on.
		if st.Paused && st.Auto {
			if err := w.Control.Resume(ctx); err != nil {
				return false, err
			}
			w.Log("the game has ended: game mode off")
		}
		w.playing, w.read = false, time.Time{}
	}
	return false, nil
}

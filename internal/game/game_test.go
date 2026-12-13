package game

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hobkeep/hobkeep/internal/home"
)

func TestList(t *testing.T) {
	root := t.TempDir()
	if _, err := Add(root, "cs2.exe"); err == nil {
		t.Error("added before the first up")
	}
	if err := os.MkdirAll(home.At(root).Config, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", `C:\cs2.exe`, "bin/cs2", " cs2", "a\nb", "a\x1b[2J", strings.Repeat("a", 65)} {
		if _, err := Add(root, bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	for _, n := range []string{"cs2.exe", "CS2.EXE", "My Game.exe"} {
		if _, err := Add(root, n); err != nil {
			t.Fatal(err)
		}
	}
	if g, err := Games(root); err != nil || !slices.Equal(g, []string{"cs2.exe", "My Game.exe"}) {
		t.Errorf("list %q %v", g, err)
	}
	if _, err := Remove(root, "doom.exe"); err == nil {
		t.Error("removed a game that is not there")
	}
	if g, err := Remove(root, "Cs2.exe"); err != nil || !slices.Equal(g, []string{"My Game.exe"}) {
		t.Errorf("after remove %q %v", g, err)
	}
}

type fakeControl struct {
	st    State
	asked int
	fail  error
}

func (c *fakeControl) State(context.Context) (State, error) { c.asked++; return c.st, c.fail }
func (c *fakeControl) Pause(context.Context, string) error {
	if c.fail == nil {
		c.st.Paused, c.st.Auto = true, true
	}
	return c.fail
}
func (c *fakeControl) Resume(context.Context) error {
	c.st.Paused, c.st.Auto = false, false
	return nil
}

func TestWatcher(t *testing.T) {
	setup := func(st State) (*fakeControl, func(after time.Duration, procs ...string) (bool, error)) {
		c := &fakeControl{st: st}
		var procs []string
		w := &Watcher{Control: c, Processes: func() ([]string, error) { return procs, nil }, Log: t.Logf, StopWhenEmpty: true}
		now := time.Unix(1e9, 0)
		return c, func(after time.Duration, p ...string) (bool, error) {
			now, procs = now.Add(after), p
			return w.tick(context.Background(), now)
		}
	}
	list := []string{"cs2.exe"}

	c, tick := setup(State{Games: list})
	expect := func(what string, paused bool) {
		t.Helper()
		if c.st.Paused != paused {
			t.Errorf("%s: paused %v", what, c.st.Paused)
		}
	}
	_, _ = tick(0, "explorer.exe", "notcs2.exe")
	expect("other programs", false)
	_, _ = tick(Every, "explorer.exe", "CS2.exe")
	expect("game starts", true)
	asked := c.asked
	_, _ = tick(time.Hour, "cs2.exe")
	if c.asked != asked {
		t.Error("asked the engine during the game")
	}
	_, _ = tick(Every)
	_, _ = tick(Every, "cs2.exe")
	expect("game restarts itself", true)
	_, _ = tick(grace)
	expect("game ended", false)

	// The user turns it off during a game: it stays off for that game.
	_, _ = tick(Every, "cs2.exe")
	expect("next game", true)
	c.st.Paused, c.st.Auto = false, false
	_, _ = tick(Every, "cs2.exe")
	expect("turned off by hand", false)
	_, _ = tick(grace)
	_, _ = tick(Every, "cs2.exe")
	expect("the game after that", true)

	// The user turned it on: the end of a game does not turn it off.
	c, tick = setup(State{Paused: true, Games: list})
	_, _ = tick(0, "cs2.exe")
	_, _ = tick(grace)
	expect("turned on by hand", true)

	// A watcher that starts after the last one died in a game.
	c, tick = setup(State{Paused: true, Auto: true})
	_, _ = tick(0)
	expect("leftover, at first", true)
	_, _ = tick(grace)
	expect("leftover", false)

	// A failure is tried again.
	c, tick = setup(State{Games: list})
	_, _ = tick(0)
	c.fail = errors.New("busy")
	if _, err := tick(Every, "cs2.exe"); err == nil {
		t.Error("no error")
	}
	c.fail = nil
	_, _ = tick(Every, "cs2.exe")
	expect("second try", true)

	if _, tick = setup(State{}); true {
		if done, err := tick(0); err != nil || !done {
			t.Errorf("empty list: %v %v", done, err)
		}
	}
}

func TestProcesses(t *testing.T) {
	got, err := Processes()
	if runtime.GOOS == "darwin" {
		return
	}
	exe, _ := os.Executable()
	if err != nil || index(got, filepath.Base(exe)) < 0 {
		t.Errorf("this test, %s, is not in %q (%v)", filepath.Base(exe), got, err)
	}
}

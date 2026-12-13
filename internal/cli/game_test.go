package cli

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/hobkeep/hobkeep/internal/game"
	"github.com/hobkeep/hobkeep/internal/wsl"
)

func TestDistroControl(t *testing.T) {
	w := &cliWSL{}
	old := wslRunner
	wslRunner = w
	t.Cleanup(func() { wslRunner = old })
	useSession(t, w)
	ctx := context.Background()
	var calls []string
	w.hobkeep = func(args []string, out io.Writer) error {
		calls = append(calls, strings.Join(args, " "))
		_, _ = io.WriteString(out, `{"paused":true,"auto":true,"games":["cs2.exe"]}`)
		return nil
	}
	// A stopped distro is left alone.
	if _, err := (distroControl{}).State(ctx); !errors.Is(err, game.ErrGone) || len(calls) != 0 {
		t.Fatalf("stopped distro: %v %q", err, calls)
	}
	w.distros = []string{wsl.DistroName}
	st, err := (distroControl{}).State(ctx)
	if err != nil || !st.Paused || !st.Auto || !slices.Equal(st.Games, []string{"cs2.exe"}) {
		t.Errorf("state %+v %v", st, err)
	}
	if err := (distroControl{}).Pause(ctx, "-My Game.exe"); err != nil {
		t.Error(err)
	}
	if err := (distroControl{}).Resume(ctx); err != nil {
		t.Error(err)
	}
	if want := []string{"game status --json", "game on --auto --reason=-My Game.exe", "game off"}; !slices.Equal(calls, want) {
		t.Errorf("calls %q", calls)
	}
}

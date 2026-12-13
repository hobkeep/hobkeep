package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hobkeep/hobkeep/internal/api"
)

func TestGameEndpoints(t *testing.T) {
	s, c, root := stackServer(t)
	ctx := context.Background()
	if st, err := c.Game(ctx); err != nil || st.Paused {
		t.Fatalf("at first: %+v %v", st, err)
	}
	for _, bad := range []string{strings.Repeat("a", 101), "a\nb", "a\x1b[2J"} {
		if _, err := c.GamePause(ctx, api.GamePauseRequest{Reason: bad}); err == nil || !strings.Contains(err.Error(), "400") {
			t.Errorf("reason %q: %v", bad, err)
		}
	}
	if st, err := c.GamePause(ctx, api.GamePauseRequest{Reason: "cs2.exe"}); err != nil || !st.Paused || st.Reason != "cs2.exe" || st.Since == nil {
		t.Fatalf("pause: %+v %v", st, err)
	}
	if st, err := c.Game(ctx); err != nil || !st.Paused {
		t.Errorf("status: %+v %v", st, err)
	}
	s.stack.busy.Lock()
	if _, err := c.GameResume(ctx); err == nil || !strings.Contains(err.Error(), "409") {
		t.Errorf("resume during up: %v", err)
	}
	s.stack.busy.Unlock()
	if st, err := c.GameResume(ctx); err != nil || st.Paused {
		t.Errorf("resume: %+v %v", st, err)
	}

	if _, err := c.GameList(ctx, api.GameListRequest{Add: "../cs2"}); err == nil || !strings.Contains(err.Error(), "400") {
		t.Errorf("add a path: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(root, "config"), 0o700); err != nil {
		t.Fatal(err)
	}
	if st, err := c.GameList(ctx, api.GameListRequest{Add: "cs2.exe"}); err != nil || len(st.Games) != 1 {
		t.Errorf("add: %+v %v", st, err)
	}
	if st, err := c.GameList(ctx, api.GameListRequest{Remove: "cs2.exe"}); err != nil || len(st.Games) != 0 {
		t.Errorf("remove: %+v %v", st, err)
	}
}

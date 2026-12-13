package engine

import (
	"context"
	"strings"
	"testing"
)

func TestGameEndpoints(t *testing.T) {
	s, c, _ := stackServer(t)
	ctx := context.Background()
	if st, err := c.Game(ctx); err != nil || st.Paused {
		t.Fatalf("at first: %+v %v", st, err)
	}
	for _, bad := range []string{strings.Repeat("a", 101), "a\nb", "a\x1b[2J"} {
		if _, err := c.GamePause(ctx, bad); err == nil || !strings.Contains(err.Error(), "400") {
			t.Errorf("reason %q: %v", bad, err)
		}
	}
	if st, err := c.GamePause(ctx, "cs2.exe"); err != nil || !st.Paused || st.Reason != "cs2.exe" || st.Since == nil {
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
}

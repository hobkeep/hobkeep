package engine

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/hobkeep/hobkeep/internal/dockercli"
	"github.com/hobkeep/hobkeep/internal/stack"
)

func TestWaitForDocker(t *testing.T) {
	starting := fmt.Errorf("%w: connection refused", dockercli.ErrNotReachable)
	missing := errors.New("docker CLI not found")
	for _, tc := range []struct {
		name  string
		errs  []error // one per call; none left means Docker answers
		until time.Duration
		calls int
		want  error
	}{
		{"ready", nil, time.Minute, 1, nil},
		{"still starting at boot", []error{starting, starting}, time.Minute, 3, nil},
		{"down long after boot", []error{starting, starting}, -time.Second, 1, dockercli.ErrNotReachable},
		{"not installed", []error{missing, missing}, time.Minute, 1, missing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			find := waitForDocker(func(context.Context) (stack.Docker, error) {
				calls++
				if calls <= len(tc.errs) {
					return nil, tc.errs[calls-1]
				}
				return fakeDocker{}, nil
			}, time.Now().Add(tc.until), time.Millisecond)
			if _, err := find(context.Background()); !errors.Is(err, tc.want) || calls != tc.calls {
				t.Errorf("%v after %d calls", err, calls)
			}
		})
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	find := waitForDocker(func(context.Context) (stack.Docker, error) { return nil, starting }, time.Now().Add(time.Hour), time.Hour)
	if _, err := find(ctx); !errors.Is(err, dockercli.ErrNotReachable) {
		t.Errorf("cancelled: %v", err)
	}
}

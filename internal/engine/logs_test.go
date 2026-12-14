package engine

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/hobkeep/hobkeep/internal/stack"
)

type logDocker struct{ fakeDocker }

func (logDocker) Run(context.Context, time.Duration, ...string) ([]byte, error) {
	return []byte(`{"Names":"hobkeep-edge","State":"running"}`), nil
}

func (logDocker) Logs(context.Context, time.Duration, ...string) ([]byte, error) {
	return []byte("2026-12-13T10:00:01Z one\n2026-12-13T10:00:02Z <two>\n"), nil
}

func TestLogs(t *testing.T) {
	s, c, _ := stackServer(t)
	s.stack.docker = func(context.Context) (stack.Docker, error) { return logDocker{}, nil }
	got, err := c.Logs(context.Background(), stack.LogQuery{Service: "edge", Lines: 10, Since: time.Date(2026, 12, 13, 10, 0, 1, 0, time.UTC)})
	if err != nil || len(got) != 1 || got[0].Text != "<two>" || got[0].Service != "hobkeep-edge" {
		t.Errorf("%+v %v", got, err)
	}
	if _, err := c.Logs(context.Background(), stack.LogQuery{Service: "postgres", Lines: 10}); err == nil || !strings.Contains(err.Error(), "there are: edge") {
		t.Errorf("unknown service: %v", err)
	}
	if _, err := c.Logs(context.Background(), stack.LogQuery{Lines: 1 << 20}); err == nil {
		t.Error("too many lines accepted")
	}
}

package tui

import (
	"context"
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/hobkeep/hobkeep/internal/api"
	"github.com/hobkeep/hobkeep/internal/buildinfo"
)

type fakeEngine struct {
	v   api.VersionResponse
	err error
}

func (f fakeEngine) Version(context.Context) (api.VersionResponse, error) { return f.v, f.err }

func step(t *testing.T, m tea.Model, msg tea.Msg) (Model, tea.Cmd) {
	t.Helper()
	next, cmd := m.Update(msg)
	return next.(Model), cmd
}

func TestDashboardShowsEngineStatus(t *testing.T) {
	info := buildinfo.Info{Version: "v0.0.0-test"}

	running := New(info, fakeEngine{v: api.VersionResponse{Engine: buildinfo.Info{Version: "v0.0.0-engine"}}})
	if !strings.Contains(running.render(), "checking") {
		t.Fatal("expected checking state before probe")
	}
	m, _ := step(t, running, running.Init()())
	if got := m.render(); !strings.Contains(got, "running v0.0.0-engine") {
		t.Fatalf("unexpected view:\n%s", got)
	}

	down := New(info, fakeEngine{err: errors.New("dial: no such file")})
	m, _ = step(t, down, down.Init()())
	if got := m.render(); !strings.Contains(got, "not running") {
		t.Fatalf("unexpected view:\n%s", got)
	}
}

func TestDashboardQuitAndRefresh(t *testing.T) {
	m := New(buildinfo.Info{}, fakeEngine{})
	if _, cmd := step(t, m, tea.KeyPressMsg{Code: 'q', Text: "q"}); cmd == nil {
		t.Fatal("q should quit")
	}
	m.checked = true
	m, cmd := step(t, m, tea.KeyPressMsg{Code: 'r', Text: "r"})
	if cmd == nil || m.checked {
		t.Fatal("r should reset state and re-probe")
	}
}

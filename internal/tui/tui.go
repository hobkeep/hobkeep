// Package tui is the Bubble Tea dashboard shown when hobkeep runs in a terminal.
package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/hobkeep/hobkeep/internal/api"
	"github.com/hobkeep/hobkeep/internal/buildinfo"
)

// Engine is the subset of the engine API client the dashboard uses.
type Engine interface {
	Version(ctx context.Context) (api.VersionResponse, error)
}

type engineStatusMsg struct {
	version *api.VersionResponse
	err     error
}

// Model is the dashboard state.
type Model struct {
	info    buildinfo.Info
	engine  Engine
	checked bool
	status  engineStatusMsg
}

// New returns the initial dashboard model.
func New(info buildinfo.Info, engine Engine) Model {
	return Model{info: info, engine: engine}
}

// Init probes the engine once on start.
func (m Model) Init() tea.Cmd { return m.probe }

func (m Model) probe() tea.Msg {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	v, err := m.engine.Version(ctx)
	if err != nil {
		return engineStatusMsg{err: err}
	}
	return engineStatusMsg{version: &v}
}

// Update handles messages.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case engineStatusMsg:
		m.checked, m.status = true, msg
	case tea.KeyPressMsg:
		switch msg.String() {
		case "q", "esc", "ctrl+c":
			return m, tea.Quit
		case "r":
			m.checked = false
			return m, m.probe
		}
	}
	return m, nil
}

var (
	titleStyle = lipgloss.NewStyle().Bold(true)
	dimStyle   = lipgloss.NewStyle().Faint(true)
	okStyle    = lipgloss.NewStyle().Foreground(lipgloss.Green)
	warnStyle  = lipgloss.NewStyle().Foreground(lipgloss.Yellow)
)

// View renders the dashboard.
func (m Model) View() tea.View {
	return tea.NewView(m.render())
}

func (m Model) render() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s\n\n", titleStyle.Render("hobkeep"), dimStyle.Render(m.info.Version))
	b.WriteString("  engine  ")
	switch {
	case !m.checked:
		b.WriteString(dimStyle.Render("checking…"))
	case m.status.err != nil:
		b.WriteString(warnStyle.Render("not running"))
	default:
		b.WriteString(okStyle.Render("running " + m.status.version.Engine.Version))
	}
	b.WriteString("\n\n")
	b.WriteString(dimStyle.Render("r refresh · q quit"))
	b.WriteString("\n")
	return b.String()
}

// Run starts the dashboard and blocks until the user quits or ctx ends.
func Run(ctx context.Context, info buildinfo.Info, engine Engine) error {
	_, err := tea.NewProgram(New(info, engine), tea.WithContext(ctx)).Run()
	return err
}

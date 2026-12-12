package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/hobkeep/hobkeep/internal/recommend"
	"github.com/hobkeep/hobkeep/internal/storage"
)

// Row is one model the picker offers, with the candidate it was sized as.
type Row struct {
	recommend.Candidate
	Picked bool
}

// Rows turns a plan into picker rows: one per model that can run (its
// best-scoring candidate), recommended picks first and ticked.
func Rows(p recommend.Plan) []Row {
	best := map[string]recommend.Candidate{}
	for _, c := range p.Candidates {
		if c.Excluded != "" {
			continue
		}
		if b, ok := best[c.Model]; !ok || c.Score > b.Score {
			best[c.Model] = c
		}
	}
	picked := map[string]bool{}
	for _, c := range p.Picks {
		picked[c.Model] = true
	}
	rows := make([]Row, 0, len(best))
	for _, c := range best {
		rows = append(rows, Row{Candidate: c, Picked: picked[c.Model]})
	}
	slices.SortFunc(rows, func(a, b Row) int {
		switch {
		case a.Picked != b.Picked:
			if a.Picked {
				return -1
			}
			return 1
		case a.Score != b.Score:
			if a.Score > b.Score {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Model, b.Model)
	})
	return rows
}

// Picker is the model chooser: Recommended picks are pre-ticked, and
// ticking or unticking updates the download size and what it leaves on
// the models drive as you go.
type Picker struct {
	rows   []Row
	cursor int
	vol    storage.Volume
	// need returns the bytes still to download for the given models
	// (files already in the models folder cost nothing).
	need      func(ids []string) uint64
	done      bool
	cancelled bool
}

// NewPicker returns a picker over rows, sizing downloads against vol.
func NewPicker(rows []Row, vol storage.Volume, need func([]string) uint64) Picker {
	return Picker{rows: rows, vol: vol, need: need}
}

// Selected returns the ticked model ids, in display order.
func (p Picker) Selected() []string {
	var ids []string
	for _, r := range p.rows {
		if r.Picked {
			ids = append(ids, r.Model)
		}
	}
	return ids
}

// Estimate is what downloading the ticked models does to the drive.
func (p Picker) Estimate() storage.Estimate {
	return storage.EstimateFor(p.vol, p.need(p.Selected()))
}

// Cancelled reports whether the user left without confirming.
func (p Picker) Cancelled() bool { return p.cancelled }

// Init does nothing: everything is known up front.
func (p Picker) Init() tea.Cmd { return nil }

// Update handles keys: up/down (or k/j) move, space toggles, a ticks the
// recommended set again, enter confirms (only if it fits), q/esc cancels.
func (p Picker) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	k, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return p, nil
	}
	switch k.String() {
	case "up", "k":
		if p.cursor > 0 {
			p.cursor--
		}
	case "down", "j":
		if p.cursor < len(p.rows)-1 {
			p.cursor++
		}
	case "space", " ":
		if len(p.rows) > 0 {
			p.rows = slices.Clone(p.rows)
			p.rows[p.cursor].Picked = !p.rows[p.cursor].Picked
		}
	case "enter":
		if p.Estimate().Fits || len(p.Selected()) == 0 {
			p.done = true
			return p, tea.Quit
		}
	case "q", "esc", "ctrl+c":
		p.cancelled = true
		return p, tea.Quit
	}
	return p, nil
}

var cursorStyle = lipgloss.NewStyle().Bold(true)

// View renders the picker.
func (p Picker) View() tea.View { return tea.NewView(p.render()) }

func (p Picker) render() string {
	var b strings.Builder
	b.WriteString(titleStyle.Render("Choose models") + "  " + dimStyle.Render("recommended ones are ticked") + "\n\n")
	if len(p.rows) == 0 {
		b.WriteString(warnStyle.Render("No catalog model fits this machine.") + "\n")
	}
	for i, r := range p.rows {
		box := "[ ]"
		if r.Picked {
			box = "[x]"
		}
		line := fmt.Sprintf("%s %-28s %-8s %-10s %6.0f tok/s  %9s", box, r.Model, r.Task, r.Placement, r.TokensPerSec, storage.Bytes(uint64(max(r.DownloadSize, 0))))
		if r.Slow {
			line += "  " + warnStyle.Render("slow")
		}
		if i == p.cursor {
			line = cursorStyle.Render("> " + line)
		} else {
			line = "  " + line
		}
		b.WriteString(line + "\n")
	}
	e := p.Estimate()
	b.WriteString("\n")
	fmt.Fprintf(&b, "  Download %s to %s. ", storage.Bytes(e.Need), p.vol.Path)
	switch {
	case !e.Fits && e.Need > 0:
		b.WriteString(warnStyle.Render("Does not fit: " + e.Reason))
	case e.Warn:
		b.WriteString(warnStyle.Render(fmt.Sprintf("Leaves %s free; the drive will be %.0f%% full.", storage.Bytes(e.FreeAfter), e.UsedAfter*100)))
	case e.Need > 0:
		b.WriteString(okStyle.Render(fmt.Sprintf("Leaves %s free.", storage.Bytes(e.FreeAfter))))
	}
	b.WriteString("\n\n" + dimStyle.Render("↑/↓ move · space tick · enter confirm · q cancel") + "\n")
	return b.String()
}

// RunPicker shows the picker and returns the chosen model ids, or
// ok=false if the user cancelled.
func RunPicker(ctx context.Context, p Picker) (ids []string, ok bool, err error) {
	m, err := tea.NewProgram(p, tea.WithContext(ctx)).Run()
	if err != nil {
		return nil, false, err
	}
	final := m.(Picker)
	if final.cancelled || !final.done {
		return nil, false, nil
	}
	return final.Selected(), true, nil
}

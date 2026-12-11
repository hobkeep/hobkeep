package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/hobkeep/hobkeep/internal/recommend"
	"github.com/hobkeep/hobkeep/internal/storage"
)

const gib = 1 << 30

func plan() recommend.Plan {
	c := func(model, task string, score float64, size int64, excluded string) recommend.Candidate {
		return recommend.Candidate{Model: model, Task: task, Score: score, DownloadSize: size, Placement: recommend.Placement("gpu"), Excluded: excluded}
	}
	chat := c("chat-8b", "chat", 8, 5*gib, "")
	code := c("coder-14b", "coding", 9, 9*gib, "")
	return recommend.Plan{
		Candidates: []recommend.Candidate{
			chat, code,
			c("chat-8b", "coding", 3, 5*gib, ""), // same model, lower score: shown once
			c("big-70b", "chat", 10, 40*gib, "needs 42 GiB"),
			c("tiny-1b", "chat", 2, 1*gib, ""),
		},
		Picks: map[string]recommend.Candidate{"chat": chat, "coding": code},
	}
}

func sizes(ids []string) uint64 {
	var n uint64
	for _, id := range ids {
		switch id {
		case "chat-8b":
			n += 5 * gib
		case "coder-14b":
			n += 9 * gib
		case "tiny-1b":
			n += 1 * gib
		}
	}
	return n
}

func press(t *testing.T, p Picker, keys ...string) (Picker, tea.Cmd) {
	t.Helper()
	var cmd tea.Cmd
	for _, k := range keys {
		var m tea.Model
		code := rune(0)
		var text string
		switch k {
		case "down":
			code = tea.KeyDown
		case "up":
			code = tea.KeyUp
		case "enter":
			code = tea.KeyEnter
		case "space":
			code = tea.KeySpace
		case "esc":
			code = tea.KeyEscape
		default:
			code, text = rune(k[0]), k
		}
		m, cmd = p.Update(tea.KeyPressMsg{Code: code, Text: text})
		p = m.(Picker)
	}
	return p, cmd
}

func TestRows(t *testing.T) {
	rows := Rows(plan())
	var got []string
	for _, r := range rows {
		got = append(got, r.Model)
	}
	if strings.Join(got, ",") != "coder-14b,chat-8b,tiny-1b" {
		t.Fatalf("rows %v", got)
	}
	if !rows[0].Picked || !rows[1].Picked || rows[2].Picked {
		t.Fatalf("recommended picks must be ticked: %+v", rows)
	}
}

func TestPickerTogglesAndSizes(t *testing.T) {
	vol := storage.Volume{Path: "/models", Total: 100 * gib, Free: 30 * gib}
	p := NewPicker(Rows(plan()), vol, sizes)
	if e := p.Estimate(); e.Need != 14*gib || !e.Fits {
		t.Fatalf("recommended: %+v", e)
	}
	// Untick the coder, tick tiny.
	p, _ = press(t, p, "space", "down", "down", "space")
	if got := strings.Join(p.Selected(), ","); got != "chat-8b,tiny-1b" {
		t.Fatalf("selected %s", got)
	}
	if e := p.Estimate(); e.Need != 6*gib {
		t.Fatalf("need %d", e.Need)
	}
	if !strings.Contains(p.render(), "[x] tiny-1b") || !strings.Contains(p.render(), "[ ] coder-14b") {
		t.Fatalf("view:\n%s", p.render())
	}
	p, cmd := press(t, p, "enter")
	if cmd == nil || !p.done || p.Cancelled() {
		t.Fatal("enter did not confirm")
	}
}

func TestPickerRefusesWhatDoesNotFit(t *testing.T) {
	vol := storage.Volume{Path: "/models", Total: 100 * gib, Free: 10 * gib}
	p := NewPicker(Rows(plan()), vol, sizes)
	if !strings.Contains(p.render(), "Does not fit") {
		t.Fatalf("view:\n%s", p.render())
	}
	p, cmd := press(t, p, "enter")
	if cmd != nil || p.done {
		t.Fatal("confirmed a download that does not fit")
	}
	p, _ = press(t, p, "space") // untick the 9 GiB coder: 5 GiB fits
	if p, cmd = press(t, p, "enter"); cmd == nil || !p.done {
		t.Fatal("could not confirm once it fits")
	}
}

func TestPickerCancel(t *testing.T) {
	p := NewPicker(Rows(plan()), storage.Volume{Path: "/m", Total: 100 * gib, Free: 90 * gib}, sizes)
	p, cmd := press(t, p, "q")
	if cmd == nil || !p.Cancelled() {
		t.Fatal("q did not cancel")
	}
}

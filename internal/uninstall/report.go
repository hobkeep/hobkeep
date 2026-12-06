package uninstall

import (
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
)

// WriteText writes the report for people.
func (r Report) WriteText(w io.Writer) error {
	title := "hobkeep uninstall report"
	if r.DryRun {
		title += " (dry run: nothing was changed)"
	}
	if _, err := fmt.Fprintf(w, "%s\n%s\nhobkeep directory: %s\n", title, r.Time.Format("2006-01-02 15:04:05 UTC"), r.Home); err != nil {
		return err
	}
	groups := []struct {
		title string
		match func(Item) bool
	}{
		{"Removed", func(it Item) bool {
			return !it.Leftover && (it.Action == ActionRemoved || it.Action == ActionGone || it.Action == ActionPlanned)
		}},
		{"Kept", func(it Item) bool { return !it.Leftover && it.Action == ActionKept }},
		{"Not removed", func(it Item) bool {
			return !it.Leftover && (it.Action == ActionFailed || it.Action == ActionRefused)
		}},
		{"Found outside the manifest", func(it Item) bool { return it.Leftover }},
	}
	for _, g := range groups {
		var items []Item
		for _, it := range r.Items {
			if g.match(it) {
				items = append(items, it)
			}
		}
		if len(items) == 0 {
			continue
		}
		if _, err := fmt.Fprintf(w, "\n%s (%d)\n", g.title, len(items)); err != nil {
			return err
		}
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		for _, it := range items {
			detail := string(it.Action)
			if it.Reason != "" {
				detail += ": " + it.Reason
			}
			fmt.Fprintf(tw, "  %s\t%s\t%s\n", it.Kind, it.ID, detail)
		}
		if err := tw.Flush(); err != nil {
			return err
		}
	}
	status := "Complete: nothing hobkeep created is left, except what is listed as kept."
	if !r.Complete {
		status = "Incomplete: some items could not be removed. Fix the reason shown and run `hobkeep uninstall` again."
	}
	if _, err := fmt.Fprintf(w, "\n%s\n", status); err != nil {
		return err
	}
	for _, n := range r.Notes {
		if _, err := fmt.Fprintf(w, "\nNote: %s\n", strings.TrimSpace(n)); err != nil {
			return err
		}
	}
	return nil
}

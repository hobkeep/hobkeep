package recommend

import (
	"slices"

	"github.com/hobkeep/hobkeep/internal/catalog"
	"github.com/hobkeep/hobkeep/internal/hardware"
)

// Settings returns how to run a model the person already chose: the best
// placement it can get on this machine, then the longest default context
// that keeps that placement. Quality, speed and licence do not matter
// here. ok is false when the model has no fit data or does not fit.
func Settings(r hardware.Report, mod catalog.Model) (c Candidate, ok bool) {
	if mod.Fit == nil {
		return Candidate{}, false
	}
	// VRAM in use right now may be a model hobkeep itself has loaded, so
	// size against the whole card less the usual desktop share.
	r.GPUs = slices.Clone(r.GPUs)
	for i := range r.GPUs {
		r.GPUs[i].FreeMemoryBytes = 0
	}
	o := Options{Custom: true, Accepted: []string{mod.Licence.ID}, anyGPU: true}
	m := Profile(r, o)
	for _, task := range []string{catalog.TaskCoding, catalog.TaskChat} { // longest context first
		e := evaluate(m, mod, task, o)
		if e.Placement == WontRun {
			continue
		}
		if !ok || slices.Index(rank, e.Placement) < slices.Index(rank, c.Placement) {
			c, ok = e, true
		}
	}
	return c, ok
}

// Package storage answers "will these downloads fit, and where?" and keeps
// the choice of models folder.
//
// Sizes are bytes. People see decimal units (GB = 10^9 bytes), the way
// drives are sold and the way the catalog's file sizes read; GiB appears
// only for memory, never for disk.
package storage

import (
	"fmt"

	"github.com/hobkeep/hobkeep/internal/hardware"
)

// GiB is 2^30 bytes, used only for the safety margin.
const GiB = 1 << 30

// WarnAbove is the share of a drive in use above which a download warns.
const WarnAbove = 0.80

// Margin is the space a download must leave free: 1 GiB or 1% of the
// drive, whichever is larger. Filling a drive to the last byte breaks the
// OS, logs and the download's own temporary file.
func Margin(total uint64) uint64 { return max(1*GiB, total/100) }

// Volume is a drive, or the drive holding a folder.
type Volume struct {
	Path string `json:"path"`
	// Total and Free are as the filesystem reports them; Free is what an
	// unprivileged process can use (reserved blocks are not counted).
	Total    uint64            `json:"total_bytes"`
	Free     uint64            `json:"free_bytes"`
	Kind     hardware.DiskKind `json:"kind,omitempty"`
	External bool              `json:"external,omitempty"`
	Note     string            `json:"note,omitempty"`
}

// Slow reports whether model load times will suffer on this volume: a
// spinning disk, a USB drive, or a bridged filesystem such as WSL2's 9P.
func (v Volume) Slow() bool { return v.Kind == hardware.DiskHDD || v.External || v.Note != "" }

// Estimate is what a download of Need bytes does to a volume.
type Estimate struct {
	Volume
	Need      uint64 `json:"need_bytes"`
	FreeAfter uint64 `json:"free_after_bytes"`
	// UsedAfter is the share of the drive in use afterwards, 0 to 1.
	UsedAfter float64 `json:"used_after"`
	// Fits is false when the download would leave less than Margin free.
	Fits bool `json:"fits"`
	// Warn is true when the drive would end above WarnAbove full.
	Warn   bool   `json:"warn,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// EstimateFor works out what downloading need bytes to v leaves.
func EstimateFor(v Volume, need uint64) Estimate {
	e := Estimate{Volume: v, Need: need}
	if v.Total == 0 || v.Free > v.Total {
		e.Reason = "the drive's size is unknown"
		return e
	}
	if need <= v.Free {
		e.FreeAfter = v.Free - need
	}
	e.UsedAfter = float64(v.Total-e.FreeAfter) / float64(v.Total)
	margin := Margin(v.Total)
	switch {
	case need > v.Free:
		e.Reason = fmt.Sprintf("needs %s, only %s free", Bytes(need), Bytes(v.Free))
	case e.FreeAfter < margin:
		e.Reason = fmt.Sprintf("would leave %s free; at least %s must stay free", Bytes(e.FreeAfter), Bytes(margin))
	default:
		e.Fits = true
	}
	e.Warn = e.UsedAfter > WarnAbove
	return e
}

// Status is a one-word verdict for tables.
func (e Estimate) Status() string {
	switch {
	case !e.Fits:
		return "won't fit"
	case e.Warn:
		return fmt.Sprintf("over %.0f%% full", WarnAbove*100)
	case e.Slow():
		return "ok, slow loads"
	}
	return "ok"
}

// Bytes formats a size in decimal units: 999 B, 1.5 KB, 4.1 GB, 2.0 TB.
// One decimal place, rounded half away from zero, so 1.95 GB reads 2.0 GB.
func Bytes(n uint64) string {
	const unit = 1000
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	v, i := float64(n), -1
	for v >= unit-0.05 && i < 4 {
		v /= unit
		i++
	}
	return fmt.Sprintf("%.1f %cB", v, "KMGTP"[i])
}

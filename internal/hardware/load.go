package hardware

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// GPULoad is what an NVIDIA GPU is doing now. A value the card does not
// report is nil.
type GPULoad struct {
	Index       int      `json:"index"`
	BusyPercent *float64 `json:"busy_percent,omitempty"`
	MemoryUsed  *float64 `json:"memory_used,omitempty"`  // bytes
	MemoryTotal *float64 `json:"memory_total,omitempty"` // bytes
	Celsius     *float64 `json:"celsius,omitempty"`
	Watts       *float64 `json:"watts,omitempty"`
}

// ReadGPULoad asks nvidia-smi. Without it there are no GPUs to report.
func ReadGPULoad(ctx context.Context, r Runner) ([]GPULoad, error) {
	out, err := r.Run(ctx, probeNvidiaLoad)
	if errors.Is(err, ErrProbeUnavailable) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return parseGPULoad(out)
}

func parseGPULoad(data []byte) ([]GPULoad, error) {
	r := csv.NewReader(bytes.NewReader(data))
	r.TrimLeadingSpace = true
	r.FieldsPerRecord = 6
	rows, err := r.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("nvidia-smi: %w", err)
	}
	num := func(s string, scale, limit float64) *float64 {
		v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
		if err != nil || !(v >= 0 && v <= limit) { // also "[N/A]" and NaN
			return nil
		}
		v *= scale
		return &v
	}
	var gpus []GPULoad
	for _, f := range rows {
		i, err := strconv.Atoi(strings.TrimSpace(f[0]))
		if err != nil || i < 0 || i > 63 {
			return nil, fmt.Errorf("nvidia-smi: bad GPU index %q", f[0])
		}
		gpus = append(gpus, GPULoad{
			Index: i, BusyPercent: num(f[1], 1, 100),
			MemoryUsed: num(f[2], 1<<20, 1<<24), MemoryTotal: num(f[3], 1<<20, 1<<24),
			Celsius: num(f[4], 1, 200), Watts: num(f[5], 1, 5000),
		})
	}
	return gpus, nil
}

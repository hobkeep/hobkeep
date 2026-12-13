// Package load samples how busy the machine is. The engine takes the samples
// and writes the latest to a file; the edge serves it as metrics. That way
// neither a container nor the edge needs access to the host.
package load

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/hobkeep/hobkeep/internal/hardware"
)

const (
	// Every is the time between two samples.
	Every = 15 * time.Second
	// maxAge is when a sample is too old to show.
	maxAge  = time.Minute
	maxFile = 64 << 10
)

// Sample is one look at the machine. Zero means not known.
type Sample struct {
	Time            time.Time          `json:"time"`
	CPUBusy         *float64           `json:"cpu_busy,omitempty"` // 0 to 1, since the last sample
	MemoryTotal     uint64             `json:"memory_total,omitempty"`
	MemoryAvailable uint64             `json:"memory_available,omitempty"`
	ModelsDiskTotal uint64             `json:"models_disk_total,omitempty"`
	ModelsDiskFree  uint64             `json:"models_disk_free,omitempty"`
	GPUs            []hardware.GPULoad `json:"gpus,omitempty"`
}

// CPUTimes are the counters of /proc/stat.
type CPUTimes struct{ Busy, Total uint64 }

// Since is the share of time the CPUs were busy between two readings.
func (c CPUTimes) Since(old CPUTimes) *float64 {
	if old.Total == 0 || c.Total <= old.Total || c.Busy < old.Busy {
		return nil
	}
	v := float64(c.Busy-old.Busy) / float64(c.Total-old.Total)
	return &v
}

// ParseCPU reads the first line of /proc/stat.
func ParseCPU(b []byte) (CPUTimes, error) {
	line, _, _ := bytes.Cut(b, []byte("\n"))
	f := strings.Fields(string(line))
	if len(f) < 9 || f[0] != "cpu" {
		return CPUTimes{}, errors.New("/proc/stat: unexpected format")
	}
	var c CPUTimes
	// user nice system idle iowait irq softirq steal; guest time is
	// already part of user.
	for i, s := range f[1:9] {
		v, err := strconv.ParseUint(s, 10, 64)
		if err != nil {
			return CPUTimes{}, fmt.Errorf("/proc/stat: %w", err)
		}
		c.Total += v
		if i != 3 && i != 4 {
			c.Busy += v
		}
	}
	return c, nil
}

// ParseMemory reads the total and available memory from /proc/meminfo.
func ParseMemory(b []byte) (total, available uint64, err error) {
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 2 {
			continue
		}
		v, err := strconv.ParseUint(f[1], 10, 54)
		if err != nil {
			continue
		}
		switch f[0] {
		case "MemTotal:":
			total = v << 10
		case "MemAvailable:":
			available = v << 10
		}
	}
	if total == 0 || available > total {
		return 0, 0, errors.New("/proc/meminfo: unexpected format")
	}
	return total, available, nil
}

// Write replaces the sample in path.
func (s Sample) Write(path string) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if err := os.WriteFile(path+".tmp", b, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

// Read returns the sample in path if it is recent.
func Read(path string, now time.Time) (Sample, bool) {
	f, err := os.Open(path) // #nosec G304 -- path from the edge's own config
	if err != nil {
		return Sample{}, false
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxFile))
	if err != nil {
		return Sample{}, false
	}
	var s Sample
	if json.Unmarshal(b, &s) != nil || now.Sub(s.Time) > maxAge || s.Time.After(now.Add(maxAge)) {
		return Sample{}, false
	}
	return s, true
}

// WriteMetrics writes the sample in Prometheus text format.
func (s Sample) WriteMetrics(w io.Writer) {
	gauge := func(name, help string, v float64) {
		fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s gauge\n%s %g\n", name, help, name, name, v)
	}
	if s.CPUBusy != nil {
		gauge("hobkeep_host_cpu_busy_ratio", "Share of time the processor was busy.", *s.CPUBusy)
	}
	if s.MemoryTotal > 0 {
		gauge("hobkeep_host_memory_total_bytes", "System memory.", float64(s.MemoryTotal))
		gauge("hobkeep_host_memory_available_bytes", "System memory programs can still get.", float64(s.MemoryAvailable))
	}
	if s.ModelsDiskTotal > 0 {
		gauge("hobkeep_models_disk_total_bytes", "Size of the drive with the models.", float64(s.ModelsDiskTotal))
		gauge("hobkeep_models_disk_free_bytes", "Free space on the drive with the models.", float64(s.ModelsDiskFree))
	}
	for _, m := range []struct {
		name, help string
		scale      float64
		of         func(hardware.GPULoad) *float64
	}{
		{"hobkeep_gpu_busy_ratio", "Share of time the GPU was busy.", 0.01, func(g hardware.GPULoad) *float64 { return g.BusyPercent }},
		{"hobkeep_gpu_memory_used_bytes", "GPU memory in use, by all programs.", 1, func(g hardware.GPULoad) *float64 { return g.MemoryUsed }},
		{"hobkeep_gpu_memory_total_bytes", "GPU memory.", 1, func(g hardware.GPULoad) *float64 { return g.MemoryTotal }},
		{"hobkeep_gpu_temperature_celsius", "GPU temperature.", 1, func(g hardware.GPULoad) *float64 { return g.Celsius }},
		{"hobkeep_gpu_power_watts", "GPU power draw.", 1, func(g hardware.GPULoad) *float64 { return g.Watts }},
	} {
		head := false
		for _, g := range s.GPUs {
			v := m.of(g)
			if v == nil {
				continue
			}
			if !head {
				fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s gauge\n", m.name, m.help, m.name)
				head = true
			}
			fmt.Fprintf(w, "%s{gpu=\"%d\"} %g\n", m.name, g.Index, *v*m.scale)
		}
	}
}

// Sampler takes samples.
type Sampler struct {
	ReadFile func(string) ([]byte, error)
	GPU      func(context.Context) ([]hardware.GPULoad, error)
	// Disk returns the size and free space of the models' drive.
	Disk func() (total, free uint64, err error)

	last CPUTimes
}

// Take takes one sample. What cannot be read is left out. With gpu false
// the GPU is left alone, so that nothing disturbs a game.
func (s *Sampler) Take(ctx context.Context, now time.Time, gpu bool) Sample {
	out := Sample{Time: now}
	if b, err := s.ReadFile("/proc/stat"); err == nil {
		if c, err := ParseCPU(b); err == nil {
			out.CPUBusy = c.Since(s.last)
			s.last = c
		}
	}
	if b, err := s.ReadFile("/proc/meminfo"); err == nil {
		out.MemoryTotal, out.MemoryAvailable, _ = ParseMemory(b)
	}
	if t, f, err := s.Disk(); err == nil {
		out.ModelsDiskTotal, out.ModelsDiskFree = t, f
	}
	if gpu {
		out.GPUs, _ = s.GPU(ctx)
	}
	return out
}

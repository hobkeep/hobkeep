package load

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hobkeep/hobkeep/internal/hardware"
)

func TestSample(t *testing.T) {
	stat := "cpu  100 0 100 700 100 0 0 0 0 0\ncpu0 1 2 3 4\n"
	busy, used := 42.0, 9e9
	asked := 0
	s := &Sampler{
		ReadFile: func(p string) ([]byte, error) {
			if p == "/proc/stat" {
				return []byte(stat), nil
			}
			return []byte("MemTotal:       32000000 kB\nMemFree: 1 kB\nMemAvailable:   20000000 kB\n"), nil
		},
		GPU: func(context.Context) ([]hardware.GPULoad, error) {
			asked++
			return []hardware.GPULoad{{Index: 0, BusyPercent: &busy, MemoryUsed: &used}}, nil
		},
		Disk: func() (uint64, uint64, error) { return 1000, 400, nil },
	}
	now := time.Now().UTC()
	if a := s.Take(context.Background(), now, true); a.CPUBusy != nil || a.MemoryTotal != 32000000<<10 || a.ModelsDiskFree != 400 {
		t.Errorf("first sample %+v", a)
	}
	stat = "cpu  200 0 150 1300 150 0 0 0 0 0\n" // 150 busy of 800
	b := s.Take(context.Background(), now, true)
	if b.CPUBusy == nil || math.Abs(*b.CPUBusy-0.1875) > 1e-9 {
		t.Errorf("cpu %v", b.CPUBusy)
	}
	n := asked
	if c := s.Take(context.Background(), now, false); asked != n || c.GPUs != nil {
		t.Error("the GPU was asked in game mode")
	}

	p := filepath.Join(t.TempDir(), "load.json")
	if _, ok := Read(p, now); ok {
		t.Error("read a missing file")
	}
	if err := b.Write(p); err != nil {
		t.Fatal(err)
	}
	got, ok := Read(p, now.Add(30*time.Second))
	if !ok {
		t.Fatal("recent sample not read")
	}
	var m strings.Builder
	got.WriteMetrics(&m)
	for _, want := range []string{"hobkeep_host_cpu_busy_ratio 0.1875\n", `hobkeep_gpu_busy_ratio{gpu="0"} 0.42` + "\n", `hobkeep_gpu_memory_used_bytes{gpu="0"} 9e+09` + "\n", "hobkeep_models_disk_free_bytes 400\n"} {
		if !strings.Contains(m.String(), want) {
			t.Errorf("no %q in\n%s", want, m.String())
		}
	}
	if strings.Contains(m.String(), "celsius") {
		t.Error("a value the card does not report is shown")
	}
	if _, ok := Read(p, now.Add(2*time.Minute)); ok {
		t.Error("read an old sample")
	}
	if err := os.WriteFile(p, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := Read(p, now); ok {
		t.Error("read a broken sample")
	}

	// Nothing readable: an empty sample, no crash.
	none := &Sampler{
		ReadFile: func(string) ([]byte, error) { return nil, errors.New("no") },
		GPU:      func(context.Context) ([]hardware.GPULoad, error) { return nil, errors.New("no") },
		Disk:     func() (uint64, uint64, error) { return 0, 0, errors.New("no") },
	}
	m.Reset()
	none.Take(context.Background(), now, true).WriteMetrics(&m)
	if m.Len() != 0 {
		t.Errorf("metrics from nothing: %s", m.String())
	}
}

package recommend

import (
	"fmt"
	"strings"

	"github.com/hobkeep/hobkeep/internal/catalog"
	"github.com/hobkeep/hobkeep/internal/hardware"
)

// Machine is the memory and bandwidth a recommendation works with.
type Machine struct {
	// GPU is the usable dedicated GPU, if any.
	GPUName   string  `json:"gpu,omitempty"`
	GPUBudget uint64  `json:"gpu_budget,omitempty"` // bytes
	GPUBW     float64 `json:"gpu_bandwidth_gbs,omitempty"`
	GPUEff    float64 `json:"gpu_efficiency,omitempty"`
	// RAMBudget is system RAM for CPU or offloaded experts.
	RAMBudget uint64  `json:"ram_budget"`
	RAMBW     float64 `json:"ram_bandwidth_gbs"`
	// Unified is true on Apple Silicon: one pool, GPU speed.
	Unified bool `json:"unified,omitempty"`
	// Estimated lists the numbers that are table look-ups or guesses
	// rather than measurements.
	Estimated []string `json:"estimated,omitempty"`
	Notes     []string `json:"notes,omitempty"`
}

// HasGPU reports whether models can run on a GPU.
func (m Machine) HasGPU() bool { return m.GPUBudget > 0 || m.Unified }

// Efficiency η: the share of peak bandwidth decode reaches (starting
// guesses, corrected per machine by the Auto benchmark later).
const (
	effCUDA   = 0.75
	effMetal  = 0.65
	effCPU    = 0.60
	effVulkan = 0.60
)

// Profile builds the memory pools from a hardware report.
func Profile(r hardware.Report, o Options) Machine {
	var m Machine
	total := r.Memory.TotalBytes
	if total > OSReserve {
		m.RAMBudget = total - OSReserve
	}
	m.RAMBW = 50
	if r.Environment == hardware.EnvWSL2 && r.Memory.HostTotalBytes > total {
		m.Notes = append(m.Notes, fmt.Sprintf("WSL2 gives Linux %.0f GiB of the host's %.0f GiB RAM; raising memory= in .wslconfig lets larger MoE models offload experts to RAM",
			float64(total)/GiB, float64(r.Memory.HostTotalBytes)/GiB))
	}
	for _, g := range r.GPUs {
		if !g.Usable {
			continue
		}
		if g.UnifiedMemory {
			bw, ok := appleBandwidth(g.Model)
			if !ok {
				bw = 100
				m.Estimated = append(m.Estimated, "unknown Apple chip; bandwidth assumed 100 GB/s")
			}
			// Metal's working set is about 2/3 of RAM up to 36 GB and 3/4
			// above, less 1 GiB. We never raise iogpu.wired_limit_mb.
			frac := 2.0 / 3
			if total > 36*GiB {
				frac = 0.75
			}
			budget := uint64(float64(total)*frac) - GiB
			m.Unified, m.GPUName, m.GPUBudget, m.GPUBW, m.GPUEff = true, g.Model, budget, bw, effMetal
			m.RAMBudget, m.RAMBW = budget, bw
			return m
		}
		if g.MemoryBytes == 0 {
			continue
		}
		free := g.FreeMemoryBytes
		if free == 0 || free > g.MemoryBytes {
			free = sub(g.MemoryBytes, AssumedDesktopVRAM)
		}
		budget := sub(sub(free, GPUMargin), o.ReserveVRAM)
		if budget <= m.GPUBudget {
			continue
		}
		bw, ok := gpuBandwidth(g.Model)
		if !ok && o.anyGPU {
			bw, ok = 200, true
		}
		if !ok {
			continue // no bandwidth figure: cannot estimate, so not recommended
		}
		eff := effCUDA
		if g.Vendor != hardware.VendorNVIDIA {
			eff = effVulkan
		}
		m.GPUName, m.GPUBudget, m.GPUBW, m.GPUEff = g.Model, budget, bw, eff
	}
	if m.GPUBudget == 0 {
		m.Notes = append(m.Notes, "no usable GPU: models run on the CPU, bandwidth-bound")
	}
	m.Estimated = append(m.Estimated, "system RAM bandwidth assumed 50 GB/s (dual-channel DDR4-3200 is 51, DDR5-6000 is 96); a benchmark will measure it")
	return m
}

func sub(a, b uint64) uint64 {
	if a > b {
		return a - b
	}
	return 0
}

type placement struct {
	where    Placement
	gpu, ram uint64
	// spill is the share of a dense model's weights in RAM.
	spill float64
}

// place finds where a variant of weight w with kv bytes of cache runs.
func (m Machine) place(f *catalog.Fit, w, kv uint64, custom bool) placement {
	need := w + kv + RuntimeOverhead
	if m.Unified {
		if need <= m.GPUBudget {
			return placement{where: Unified, gpu: need}
		}
		return placement{where: WontRun}
	}
	if m.GPUBudget > 0 {
		if need <= m.GPUBudget {
			return placement{where: GPU, gpu: need}
		}
		if f.MoE {
			shared := uint64(f.SharedBytes) // #nosec G115 -- validated positive
			gpu := shared + kv + RuntimeOverhead
			ram := w - shared
			if gpu <= m.GPUBudget && ram <= m.RAMBudget {
				return placement{where: GPUMoE, gpu: gpu, ram: ram}
			}
		} else {
			over := need - m.GPUBudget
			if spill := float64(over) / float64(w); custom && spill <= DenseSpillLimit && over <= m.RAMBudget {
				return placement{where: GPUDense, gpu: m.GPUBudget, ram: over, spill: spill}
			}
		}
	}
	if need <= m.RAMBudget {
		return placement{where: CPU, ram: need}
	}
	return placement{where: WontRun}
}

// speed estimates decode tokens/s: bytes read per token over effective
// bandwidth, adding the time on each pool when a model is split. Each
// token also reads the KV cache, so speed falls with context.
func (m Machine) speed(f *catalog.Fit, w, kv uint64, p placement) float64 {
	active := float64(w)
	if f.MoE {
		active = float64(f.ActiveBytes)
	}
	gbs := func(bw, eff float64) float64 { return bw * eff * 1e9 }
	var t float64 // seconds per token
	switch p.where {
	case GPU, Unified:
		t = (active + float64(kv)) / gbs(m.GPUBW, m.GPUEff)
	case GPUMoE:
		shared := min(float64(f.SharedBytes), active)
		experts := active - shared
		t = (shared+float64(kv))/gbs(m.GPUBW, m.GPUEff) + experts/gbs(m.RAMBW, effCPU)
	case GPUDense:
		t = (active*(1-p.spill)+float64(kv))/gbs(m.GPUBW, m.GPUEff) + active*p.spill/gbs(m.RAMBW, effCPU)
	case CPU:
		t = (active + float64(kv)) / gbs(m.RAMBW, effCPU)
	default:
		return 0
	}
	return 1 / t
}

// bothFit reports whether two picks can stay loaded together.
func (m Machine) bothFit(a, b Candidate) bool {
	return a.GPUBytes+b.GPUBytes <= m.GPUBudget && a.RAMBytes+b.RAMBytes <= m.RAMBudget
}

// Bandwidth in GB/s, from vendor specifications. Matched on the model
// name as detection reports it.
var gpuBW = []struct {
	match string
	gbs   float64
}{
	{"rtx 5090", 1792}, {"rtx 5080", 960}, {"rtx 5070 ti", 896}, {"rtx 5070", 672},
	{"rtx 5060 ti", 448}, {"rtx 5060", 448},
	{"rtx 4090", 1008}, {"rtx 4080", 717}, {"rtx 4070 ti super", 672}, {"rtx 4070 ti", 504},
	{"rtx 4070 super", 504}, {"rtx 4070", 504}, {"rtx 4060 ti", 288}, {"rtx 4060", 272},
	{"rtx 3090", 936}, {"rtx 3080", 760}, {"rtx 3070", 448}, {"rtx 3060 ti", 448}, {"rtx 3060", 360},
	{"rx 9070 xt", 640}, {"rx 7900 xtx", 960}, {"rx 7900 xt", 800}, {"rx 7600", 288},
	// Intel Arc: laptop parts first, since "arc a770" is in "arc a770m".
	{"arc a770m", 512}, {"arc a730m", 336}, {"arc a550m", 224}, {"arc a370m", 112}, {"arc a350m", 112},
	{"arc a770", 512}, {"arc a750", 512}, {"arc a580", 512}, {"arc a380", 186}, {"arc a310", 124},
	{"arc pro b60", 456}, {"arc pro b50", 224}, {"arc b580", 456}, {"arc b570", 380},
}

func gpuBandwidth(model string) (float64, bool) {
	s := strings.ToLower(model)
	for _, e := range gpuBW {
		if strings.Contains(s, e.match) {
			return e.gbs, true
		}
	}
	return 0, false
}

var appleBW = []struct {
	match string
	gbs   float64
}{
	{"m5 max", 614}, {"m5 pro", 307}, {"m5", 153},
	{"m4 max", 546}, {"m4 pro", 273}, {"m4", 120},
	{"m3 max", 400}, {"m3 pro", 150}, {"m3", 100},
	{"m2 ultra", 800}, {"m2 max", 400}, {"m2 pro", 200}, {"m2", 100},
	{"m1 ultra", 800}, {"m1 max", 400}, {"m1 pro", 200}, {"m1", 68},
}

func appleBandwidth(model string) (float64, bool) {
	s := strings.ToLower(model)
	for _, e := range appleBW {
		if strings.Contains(s, e.match) {
			return e.gbs, true
		}
	}
	return 0, false
}

// Package recommend decides which catalog models fit this machine, where
// each would run, how fast, and which to pick per task.
//
// The rules (see the model selection matrix): size a model by its measured
// file size plus its own KV cost per token, never by parameter count;
// predict decode speed from memory bandwidth; and treat a mixture-of-
// experts model with its experts in system RAM as a first-class placement.
package recommend

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/hobkeep/hobkeep/internal/catalog"
	"github.com/hobkeep/hobkeep/internal/hardware"
)

// GiB is 2^30 bytes. Every size in this package is in bytes; the UI says
// GB for 10^9 and GiB for 2^30 and never mixes them.
const GiB = 1 << 30

// Defaults from the selection matrix.
const (
	DefaultChatContext   = 16 << 10
	DefaultCodingContext = 32 << 10
	RuntimeOverhead      = 1 * GiB // CUDA/Metal context and compute buffers
	GPUMargin            = GiB / 2 // on dedicated GPUs
	OSReserve            = 6 * GiB // system RAM kept for the OS and apps
	AssumedDesktopVRAM   = GiB     // when free VRAM is unknown
	DenseSpillLimit      = 0.15    // of a dense model, Custom mode only
	MergeWithin          = 0.05    // coding pick used for chat within 5%
	chatFloor            = 10.0    // tok/s
	codingFloor          = 15.0    // tok/s
	cpuOnlyFloor         = 5.0     // tok/s, on machines with no usable GPU
)

// Placement is where a model runs.
type Placement string

// Placements, best first.
const (
	GPU         Placement = "gpu"
	GPUMoE      Placement = "gpu+ram-moe"   // experts in system RAM
	GPUDense    Placement = "gpu+ram-dense" // dense layers spilled; Custom only
	CPU         Placement = "cpu"
	Unified     Placement = "unified" // Apple Silicon and similar
	WontRun     Placement = "won't run"
	placeUnseen Placement = ""
)

// rank orders placements, best first.
var rank = []Placement{GPU, Unified, GPUMoE, GPUDense, CPU, WontRun}

// Options tune a recommendation.
type Options struct {
	// Context per task, in tokens. Zero means the default.
	ChatContext, CodingContext int64
	// ReserveVRAM is held back on the GPU for games and the desktop
	// (game-mode headroom), on top of what is already in use.
	ReserveVRAM uint64
	// Licences are the licence ids allowed without acceptance; nil means
	// Apache-2.0 and MIT. Accepted adds ids the person accepted.
	Licences []string
	Accepted []string
	// Custom allows dense GPU+RAM spills, which are slow.
	Custom bool
	// anyGPU accepts a GPU with no bandwidth figure. Its speed is then a
	// guess, which is fine for running a model and not for picking one.
	anyGPU bool
}

func (o Options) context(task string) int64 {
	switch task {
	case catalog.TaskChat:
		if o.ChatContext > 0 {
			return o.ChatContext
		}
		return DefaultChatContext
	default:
		if o.CodingContext > 0 {
			return o.CodingContext
		}
		return DefaultCodingContext
	}
}

func (o Options) licenceOK(id string) bool {
	allowed := o.Licences
	if allowed == nil {
		allowed = []string{"Apache-2.0", "MIT"}
	}
	return slices.Contains(allowed, id) || slices.Contains(o.Accepted, id)
}

// Candidate is one catalog variant evaluated for one task.
type Candidate struct {
	Model     string    `json:"model"` // catalog id
	Family    string    `json:"family"`
	Quant     string    `json:"quant"`
	Task      string    `json:"task"`
	Context   int64     `json:"context"`
	KVType    string    `json:"kv_type"`
	Placement Placement `json:"placement"`
	// GPUBytes and RAMBytes are the memory it needs on each pool.
	GPUBytes uint64 `json:"gpu_bytes,omitempty"`
	RAMBytes uint64 `json:"ram_bytes,omitempty"`
	// TokensPerSec is the estimated decode speed at Context.
	TokensPerSec float64 `json:"tokens_per_sec"`
	Score        float64 `json:"score"`
	DownloadSize int64   `json:"download_size"`
	// Flags are the llama.cpp server flags the placement implies.
	Flags []string `json:"flags,omitempty"`
	// Excluded says why the candidate cannot be picked; empty if it can.
	Excluded string `json:"excluded,omitempty"`
	Slow     bool   `json:"slow,omitempty"`
}

// Plan is a recommendation.
type Plan struct {
	Machine    Machine     `json:"machine"`
	Candidates []Candidate `json:"candidates"`
	// Picks per task; a task with no pick is absent.
	Picks map[string]Candidate `json:"picks"`
	// Merged is true when one model serves both tasks to avoid swaps.
	Merged bool     `json:"merged,omitempty"`
	Notes  []string `json:"notes,omitempty"`
}

// Recommend evaluates every recommendable catalog model for each task.
func Recommend(r hardware.Report, cat *catalog.Catalog, o Options) Plan {
	m := Profile(r, o)
	p := Plan{Machine: m, Picks: map[string]Candidate{}, Notes: slices.Clone(m.Notes)}
	for _, task := range []string{catalog.TaskChat, catalog.TaskCoding} {
		for _, mod := range cat.Models {
			if mod.Fit == nil {
				continue
			}
			if _, ok := mod.Fit.Quality[task]; !ok {
				continue
			}
			p.Candidates = append(p.Candidates, evaluate(m, mod, task, o))
		}
	}
	for _, task := range []string{catalog.TaskChat, catalog.TaskCoding} {
		if c, ok := best(p.Candidates, task); ok {
			p.Picks[task] = c
		}
	}
	p.merge()
	if len(p.Candidates) == 0 {
		p.Notes = append(p.Notes, "the catalog has no models with fit data to recommend")
	}
	return p
}

func evaluate(m Machine, mod catalog.Model, task string, o Options) Candidate {
	f := mod.Fit
	c := Candidate{
		Model: mod.ID, Family: f.Family, Quant: f.Quant, Task: task,
		Context: min(o.context(task), f.MaxContext), DownloadSize: mod.Size(),
	}
	q := f.Quality[task] * quantFactor(f.Quant)
	switch {
	case !o.licenceOK(mod.Licence.ID):
		c.Placement, c.Excluded = WontRun, "licence "+mod.Licence.ID+" not accepted"
		return c
	case quantBits(f.Quant) < 3:
		c.Placement, c.Excluded = WontRun, "below 3-bit"
		return c
	}
	// An f16 cache unless a q8_0 cache, half the size, gets a better
	// placement (a model fully on the GPU rather than on the CPU).
	bestRank := len(rank)
	// Catalog validation bounds sizes, KV costs and contexts as positive.
	w := uint64(mod.Size()) // #nosec G115 -- validated positive
	for _, kv := range []string{"f16", "q8_0"} {
		k, ok := f.KVBytesPerToken[kv]
		if !ok {
			continue
		}
		kvb := uint64(k) * uint64(c.Context) // #nosec G115 -- validated positive, at most 64 MiB x 16M
		pl := m.place(f, w, kvb, o.Custom)
		r := slices.Index(rank, pl.where)
		if pl.where == WontRun || r >= bestRank {
			continue
		}
		bestRank = r
		c.KVType, c.Placement, c.GPUBytes, c.RAMBytes = kv, pl.where, pl.gpu, pl.ram
		c.TokensPerSec = m.speed(f, w, kvb, pl)
		c.Flags = flags(pl.where, kv)
	}
	if c.Placement == placeUnseen {
		c.Placement, c.Excluded = WontRun, "does not fit in memory"
		return c
	}
	c.Score = q
	floor := chatFloor
	if task == catalog.TaskCoding {
		floor = codingFloor
	}
	if !m.HasGPU() {
		floor = cpuOnlyFloor
		c.Slow = c.TokensPerSec < chatFloor
	}
	if c.TokensPerSec < floor {
		c.Excluded = fmt.Sprintf("about %.0f tok/s, under the %.0f tok/s floor for %s", c.TokensPerSec, floor, task)
	}
	return c
}

func flags(p Placement, kv string) []string {
	var out []string
	switch p {
	case GPU, Unified:
		out = append(out, "--n-gpu-layers", "999")
	case GPUMoE:
		out = append(out, "--n-gpu-layers", "999", "--cpu-moe")
	case GPUDense:
		out = append(out, "--n-gpu-layers", "auto")
	case CPU:
		out = append(out, "--n-gpu-layers", "0")
	}
	if kv == "q8_0" {
		out = append(out, "--flash-attn", "on", "--cache-type-k", "q8_0", "--cache-type-v", "q8_0")
	}
	return out
}

// best is the highest-scoring pickable candidate for task; ties go to the
// faster one, then the smaller download.
func best(cs []Candidate, task string) (Candidate, bool) {
	var ok []Candidate
	for _, c := range cs {
		if c.Task == task && c.Excluded == "" {
			ok = append(ok, c)
		}
	}
	if len(ok) == 0 {
		return Candidate{}, false
	}
	slices.SortStableFunc(ok, func(a, b Candidate) int {
		return cmp.Or(
			cmp.Compare(b.Score, a.Score),
			cmp.Compare(b.TokensPerSec, a.TokensPerSec),
			cmp.Compare(a.DownloadSize, b.DownloadSize),
			strings.Compare(a.Model, b.Model),
		)
	})
	return ok[0], true
}

// merge uses the coding pick for chat too when the two cannot both stay
// resident and it is within MergeWithin of the chat pick on chat. Swapping
// models costs 5 to 60 seconds on every switch.
func (p *Plan) merge() {
	chat, okc := p.Picks[catalog.TaskChat]
	code, okd := p.Picks[catalog.TaskCoding]
	if !okc || !okd || chat.Model == code.Model {
		return
	}
	if p.Machine.bothFit(chat, code) {
		return
	}
	for _, c := range p.Candidates {
		if c.Task == catalog.TaskChat && c.Model == code.Model && c.Excluded == "" && c.Score >= chat.Score*(1-MergeWithin) {
			p.Picks[catalog.TaskChat] = c
			p.Merged = true
			return
		}
	}
}

// quantFactor discounts quality for lossier quants (starting guesses from
// the matrix, to be replaced by measurement).
func quantFactor(q string) float64 {
	switch strings.ToUpper(q) {
	case "F16", "BF16", "F32", "Q8_0", "MXFP4":
		return 1.00
	case "Q6_K":
		return 0.99
	case "Q5_K_M", "Q5_K_S", "Q5_0":
		return 0.98
	case "Q4_K_M", "Q4_K_S", "Q4_0", "Q4_1", "IQ4_NL":
		return 0.96
	case "IQ4_XS":
		return 0.95
	case "Q3_K_L", "Q3_K_M", "IQ3_M", "IQ3_S":
		return 0.91
	case "Q3_K_S", "IQ3_XS", "IQ3_XXS":
		return 0.88
	}
	return 0.85
}

// quantBits is the nominal bit width of a quant name.
func quantBits(q string) int {
	q = strings.ToUpper(q)
	switch {
	case strings.HasPrefix(q, "F32"):
		return 32
	case strings.HasPrefix(q, "F16"), strings.HasPrefix(q, "BF16"):
		return 16
	case q == "MXFP4":
		return 4
	}
	for _, p := range []string{"IQ", "Q", "TQ"} {
		if rest, ok := strings.CutPrefix(q, p); ok && rest != "" && rest[0] >= '0' && rest[0] <= '9' {
			return int(rest[0] - '0')
		}
	}
	return 0
}

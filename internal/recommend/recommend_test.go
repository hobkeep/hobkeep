package recommend

import (
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hobkeep/hobkeep/internal/catalog"
	"github.com/hobkeep/hobkeep/internal/hardware"
)

var update = flag.Bool("update", false, "rewrite golden files")

func testCatalog(t *testing.T) *catalog.Catalog {
	t.Helper()
	b, err := os.ReadFile("testdata/catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	c, err := catalog.Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func fixture(t *testing.T, name string) hardware.Report {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "hardware", "testdata", "machines", name, "expected.json"))
	if err != nil {
		t.Fatal(err)
	}
	var r hardware.Report
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

// gpu8 is a synthetic 8 GB card with 32 GB of RAM.
func gpu8() hardware.Report {
	return hardware.Report{
		OS: "linux", Environment: hardware.EnvNative,
		Memory: hardware.Memory{TotalBytes: 32 * GiB},
		GPUs:   []hardware.GPU{{Vendor: hardware.VendorNVIDIA, Model: "NVIDIA GeForce RTX 4060", MemoryBytes: 8 * GiB, FreeMemoryBytes: 7 * GiB, Usable: true}},
	}
}

func summary(p Plan) string {
	var b strings.Builder
	m := p.Machine
	fmt.Fprintf(&b, "gpu %q budget %.2f GiB at %.0f GB/s; ram budget %.2f GiB; unified %v\n", m.GPUName, float64(m.GPUBudget)/GiB, m.GPUBW, float64(m.RAMBudget)/GiB, m.Unified)
	for _, task := range []string{catalog.TaskChat, catalog.TaskCoding} {
		if c, ok := p.Picks[task]; ok {
			fmt.Fprintf(&b, "pick %-6s %s on %s, kv %s, %dk ctx, %.0f tok/s, score %.3f\n", task, c.Model, c.Placement, c.KVType, c.Context>>10, c.TokensPerSec, c.Score)
		} else {
			fmt.Fprintf(&b, "pick %-6s none\n", task)
		}
	}
	fmt.Fprintf(&b, "merged %v\n", p.Merged)
	for _, c := range p.Candidates {
		ex := c.Excluded
		if ex == "" {
			ex = "ok"
		}
		fmt.Fprintf(&b, "  %-6s %-24s %-14s %5.0f tok/s  %s\n", c.Task, c.Model, c.Placement, c.TokensPerSec, ex)
	}
	for _, n := range p.Notes {
		fmt.Fprintf(&b, "note: %s\n", n)
	}
	return b.String()
}

func TestGolden(t *testing.T) {
	cat := testCatalog(t)
	machines := map[string]hardware.Report{"gpu8-synthetic": gpu8()}
	for _, n := range []string{"windows11-ryzen9600x-rtx5060ti", "wsl2-ryzen9600x-rtx5060ti", "macbook-air-m4", "linux-nvidia-no-driver", "linux-ryzen7-rx7900xt", "linux-i7-10700-arc-b580"} {
		machines[n] = fixture(t, n)
	}
	for name, r := range machines {
		got := summary(Recommend(r, cat, Options{}))
		path := filepath.Join("testdata", "golden", name+".txt")
		if *update {
			_ = os.MkdirAll(filepath.Dir(path), 0o755)
			if err := os.WriteFile(path, []byte(got), 0o600); err != nil {
				t.Fatal(err)
			}
			continue
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if got != string(want) {
			t.Errorf("%s differs from %s (run with -update and review the diff):\n%s", name, path, got)
		}
	}
}

// TestMuzPC checks the matrix's picks for an RTX 5060 Ti 16 GB with 32 GB
// of DDR5: 35B-A3B with experts in RAM for chat, 27B at 3-bit with a q8_0
// cache for coding.
func TestMuzPC(t *testing.T) {
	p := Recommend(fixture(t, "windows11-ryzen9600x-rtx5060ti"), testCatalog(t), Options{})
	chat, code := p.Picks[catalog.TaskChat], p.Picks[catalog.TaskCoding]
	if chat.Model != "qwen3.6-35b-a3b-q4_k_m" || chat.Placement != GPUMoE || !contains(chat.Flags, "--cpu-moe") {
		t.Errorf("chat %+v", chat)
	}
	if code.Model != "qwen3.8-27b-iq3_xxs" || code.Placement != GPU || code.KVType != "q8_0" || code.Context != 32<<10 {
		t.Errorf("coding %+v", code)
	}
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

func TestFitMaths(t *testing.T) {
	m := Machine{GPUBudget: 15 * GiB, GPUBW: 448, GPUEff: effCUDA, RAMBudget: 26 * GiB, RAMBW: 96}
	dense := &catalog.Fit{KVBytesPerToken: map[string]int64{"f16": 128 << 10}}
	// Qwen3 8B Q4_K (~5 GB) at short context: 0.75 × 448 / 5 ≈ 67 tok/s;
	// Hardware Corner measured 69 on an RTX 5060 Ti.
	pl := m.place(dense, 5e9, 0, false)
	if pl.where != GPU || pl.gpu != 5e9+RuntimeOverhead {
		t.Fatalf("placement %+v", pl)
	}
	if s := m.speed(dense, 5e9, 0, pl); math.Abs(s-67.2) > 0.1 {
		t.Errorf("speed %v", s)
	}
	// The same model at 32k context reads 4 GiB of cache per token too.
	kv := uint64(32<<10) * (128 << 10)
	if s := m.speed(dense, 5e9, kv, m.place(dense, 5e9, kv, false)); s > 40 || s < 30 {
		t.Errorf("speed at 32k %v (measured 39)", s)
	}
	// CPU: a 7B Q4 (~4.4 GB) on dual-channel DDR5-6000 (96 GB/s) ≈ 13 tok/s.
	cpu := Machine{RAMBudget: 26 * GiB, RAMBW: 96}
	pl = cpu.place(dense, 4.4e9, 0, false)
	if s := cpu.speed(dense, 4.4e9, 0, pl); pl.where != CPU || math.Abs(s-13.1) > 0.1 {
		t.Errorf("cpu %v %v", pl.where, s)
	}
	// Exactly at the budget fits; one byte over does not.
	exact := 15*GiB - RuntimeOverhead
	if m.place(dense, uint64(exact), 0, false).where != GPU {
		t.Error("exact fit refused")
	}
	if m.place(dense, uint64(exact)+1, 0, false).where == GPU {
		t.Error("one byte over placed on the GPU")
	}
	// A dense spill only in Custom mode, and only up to 15%.
	w := uint64(16 * GiB) // 2 GiB over: 12.5%
	if got := m.place(dense, w, 0, false).where; got != CPU {
		t.Errorf("non-custom spill: %v", got)
	}
	if got := m.place(dense, w, 0, true); got.where != GPUDense || math.Abs(got.spill-0.125) > 1e-9 {
		t.Errorf("custom spill: %+v", got)
	}
	// MoE: shared weights on the GPU, experts in RAM.
	moe := &catalog.Fit{MoE: true, ActiveBytes: 2e9, SharedBytes: 1.6e9, KVBytesPerToken: map[string]int64{"f16": 40 << 10}}
	pl = m.place(moe, 24e9, 0, false)
	if pl.where != GPUMoE || pl.gpu != 1.6e9+RuntimeOverhead || pl.ram != 22.4e9 {
		t.Errorf("moe %+v", pl)
	}
}

func TestProfile(t *testing.T) {
	m := Profile(fixture(t, "windows11-ryzen9600x-rtx5060ti"), Options{ReserveVRAM: 2 * GiB})
	free := uint64(15877537792)
	if m.GPUBudget != free-GPUMargin-2*GiB || m.GPUBW != 448 || m.RAMBudget != 33385795584-OSReserve {
		t.Errorf("%+v", m)
	}
	mac := Profile(fixture(t, "macbook-air-m4"), Options{})
	total := float64(16 * GiB)
	if !mac.Unified || mac.GPUBW != 120 || mac.GPUBudget != uint64(total*2/3)-GiB {
		t.Errorf("mac %+v", mac)
	}
	cpu := Profile(fixture(t, "linux-nvidia-no-driver"), Options{})
	if cpu.HasGPU() {
		t.Errorf("unusable GPU used: %+v", cpu)
	}
}

func TestExclusions(t *testing.T) {
	p := Recommend(fixture(t, "linux-ryzen7-rx7900xt"), testCatalog(t), Options{})
	for _, c := range p.Candidates {
		switch c.Model {
		case "flash-next-q4_k_m":
			if !strings.Contains(c.Excluded, "licence") {
				t.Errorf("unaccepted licence: %+v", c)
			}
		case "qwen3.8-27b-q2_k":
			if c.Excluded != "below 3-bit" {
				t.Errorf("2-bit: %+v", c)
			}
		}
	}
	p = Recommend(fixture(t, "linux-ryzen7-rx7900xt"), testCatalog(t), Options{Accepted: []string{"Qwen-Community-1.0"}})
	for _, c := range p.Candidates {
		if c.Model == "flash-next-q4_k_m" && strings.Contains(c.Excluded, "licence") {
			t.Errorf("accepted licence still refused: %+v", c)
		}
	}
}

func TestQuantBits(t *testing.T) {
	for q, want := range map[string]int{"Q4_K_M": 4, "IQ3_XXS": 3, "Q2_K": 2, "IQ1_M": 1, "Q8_0": 8, "BF16": 16, "MXFP4": 4, "TQ1_0": 1} {
		if got := quantBits(q); got != want {
			t.Errorf("%s: %d", q, got)
		}
	}
}

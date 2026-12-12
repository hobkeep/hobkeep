package recommend

import (
	"slices"
	"testing"

	"github.com/hobkeep/hobkeep/internal/catalog"
	"github.com/hobkeep/hobkeep/internal/hardware"
)

func model(t *testing.T, id string) catalog.Model {
	t.Helper()
	m, ok := testCatalog(t).Model(id)
	if !ok {
		t.Fatalf("no %s in the test catalog", id)
	}
	return m
}

func TestSettings(t *testing.T) {
	r := fixture(t, "windows11-ryzen9600x-rtx5060ti")
	// hobkeep's own loaded model must not push the next start to the CPU.
	r.GPUs[0].FreeMemoryBytes = GiB
	c, ok := Settings(r, model(t, "qwen3.5-9b-q4_k_m"))
	if !ok || c.Placement != GPU || c.Context != DefaultCodingContext || !slices.Contains(c.Flags, "999") {
		t.Fatalf("9b on 16 GB: %+v %v", c, ok)
	}
	if r.GPUs[0].FreeMemoryBytes != GiB {
		t.Fatal("the caller's report was changed")
	}
	// A card with no bandwidth figure still runs models on the GPU.
	r.GPUs[0].Model = "NVIDIA Something New"
	if c, ok = Settings(r, model(t, "qwen3.5-9b-q4_k_m")); !ok || c.Placement != GPU {
		t.Fatalf("unknown card: %+v %v", c, ok)
	}
	r.GPUs = nil
	if c, ok = Settings(r, model(t, "qwen3.5-9b-q4_k_m")); !ok || c.Placement != CPU {
		t.Fatalf("no GPU: %+v %v", c, ok)
	}
	if _, ok = Settings(hardware.Report{}, model(t, "qwen3.5-9b-q4_k_m")); ok {
		t.Fatal("fits a machine with no memory")
	}
	if _, ok = Settings(r, catalog.Model{ID: "x"}); ok {
		t.Fatal("settings without fit data")
	}
}

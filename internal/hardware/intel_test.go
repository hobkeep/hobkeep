package hardware

import (
	"fmt"
	"strings"
	"testing"
)

// bar2 is a sysfs resource file whose BAR 2 has the given size.
func bar2(size uint64) string {
	if size == 0 {
		return ""
	}
	return "0x0000000084000000 0x0000000084ffffff 0x0000000000040200\n" +
		"0x0000000000000000 0x0000000000000000 0x0000000000000000\n" +
		fmt.Sprintf("0x0000006000000000 0x%016x 0x000000000014220c\n", 0x6000000000+size-1)
}

func TestArcMemory(t *testing.T) {
	a770, b580 := arcCards["0x56a0"], arcCards["0xe20b"]
	for _, c := range []struct {
		name string
		card arcCard
		bar  uint64
		want uint64
	}{
		{"A770 16GB, Resizable BAR", a770, 16 * GiB, 16 * GiB},
		{"A770 8GB, Resizable BAR", a770, 8 * GiB, 8 * GiB},
		{"A770, no Resizable BAR: the smaller size", a770, 256 << 20, 8 * GiB},
		{"A770, no resource file", a770, 0, 8 * GiB},
		{"B580: the BAR is rounded up to 16 GiB", b580, 16 * GiB, 12 * GiB},
		{"B580, no Resizable BAR", b580, 256 << 20, 12 * GiB},
	} {
		if got := arcMemory(c.card, bar2(c.bar)); got != c.want {
			t.Errorf("%s: %d GiB, want %d GiB", c.name, got/GiB, c.want/GiB)
		}
	}
}

func TestBarSize(t *testing.T) {
	if got := barSize(bar2(16*GiB), 2); got != 16*GiB {
		t.Errorf("BAR 2 = %d", got)
	}
	for _, bad := range []string{"", "0x1 0x2", "zz zz zz\nzz zz zz\nzz zz zz", "a\nb\n0x10 0x1 0x0"} {
		if got := barSize(bad, 2); got != 0 {
			t.Errorf("barSize(%q) = %d, want 0", bad, got)
		}
	}
}

func TestIntelUsable(t *testing.T) {
	arc := GPU{Vendor: VendorIntel, Model: "Intel Arc B580", MemoryBytes: 12 * GiB, Driver: "xe", RenderNode: "/dev/dri/renderD129"}
	if ok, why := intelUsable(arc, "amd64"); !ok {
		t.Errorf("B580 on xe not usable: %s", why)
	}
	i915 := arc
	i915.Driver = "i915"
	if ok, _ := intelUsable(i915, "amd64"); !ok {
		t.Error("B580 on i915 not usable")
	}
	for name, c := range map[string]struct {
		g    GPU
		arch string
		want string
	}{
		"integrated":     {GPU{Vendor: VendorIntel, Driver: "i915", RenderNode: "/dev/dri/renderD128"}, "amd64", "integrated graphics"},
		"no driver":      {func() GPU { g := arc; g.Driver = ""; return g }(), "amd64", "driver"},
		"no render node": {func() GPU { g := arc; g.RenderNode = ""; return g }(), "amd64", "render node"},
		"arm64":          {arc, "arm64", "x86-64"},
	} {
		if ok, why := intelUsable(c.g, c.arch); ok || !strings.Contains(why, c.want) {
			t.Errorf("%s: usable=%v %q, want unusable with %q", name, ok, why, c.want)
		}
	}
}

func TestLinuxIntelArc(t *testing.T) {
	r := detectFixture(t, "linux-i7-10700-arc-b580")
	if len(r.GPUs) != 2 {
		t.Fatalf("gpus = %+v", r.GPUs)
	}
	igpu, arc := r.GPUs[0], r.GPUs[1]
	if igpu.Usable || igpu.MemoryBytes != 0 || !strings.Contains(igpu.Reason, "integrated") {
		t.Errorf("integrated GPU = %+v", igpu)
	}
	if !arc.Usable || arc.Model != "Intel Arc B580" || arc.MemoryBytes != 12*GiB || arc.Driver != "xe" || arc.RenderNode != "/dev/dri/renderD129" {
		t.Errorf("Arc = %+v", arc)
	}
}

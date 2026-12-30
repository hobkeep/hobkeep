package hardware

import (
	"slices"
	"strconv"
	"strings"
)

// arcCard is a discrete Intel Arc GPU hobkeep can run models on.
type arcCard struct {
	Name string
	// GiB lists the memory sizes the card is sold with, smallest first.
	GiB []uint64
}

// arcCards are the discrete Arc GPUs, by PCI device ID, with the names
// pciutils' pci.ids gives them and the memory sizes Intel sells them with.
// The IDs are in the kernel's include/drm/intel/pciids.h (DG2, BMG).
//
// Integrated Intel graphics are left out on purpose: they share the
// system RAM, and generating tokens is bound by memory bandwidth, so they
// are no faster than the CPU reading the same RAM (llama.cpp's Vulkan
// backend measures about 0.8 to 1.2 times the CPU on Iris Xe). Their only
// gain, reading prompts faster, is not worth a second runtime image.
//
// Linux does not report an Arc card's memory: the xe driver removed its
// sysfs file in 2023 and i915 never had one. So it comes from this table.
var arcCards = map[string]arcCard{
	// Alchemist (DG2), desktop.
	"0x56a0": {"Intel Arc A770", []uint64{8, 16}},
	"0x56a1": {"Intel Arc A750", []uint64{8}},
	"0x56a2": {"Intel Arc A580", []uint64{8}},
	"0x56a5": {"Intel Arc A380", []uint64{6}},
	"0x56a6": {"Intel Arc A310", []uint64{4}},
	// Alchemist (DG2), laptops.
	"0x5690": {"Intel Arc A770M", []uint64{16}},
	"0x5691": {"Intel Arc A730M", []uint64{8, 12}},
	"0x5692": {"Intel Arc A550M", []uint64{8}},
	"0x5693": {"Intel Arc A370M", []uint64{4}},
	"0x5694": {"Intel Arc A350M", []uint64{4}},
	// Battlemage (BMG).
	"0xe20b": {"Intel Arc B580", []uint64{12}},
	"0xe20c": {"Intel Arc B570", []uint64{10}},
	"0xe211": {"Intel Arc Pro B60", []uint64{24}},
	"0xe212": {"Intel Arc Pro B50", []uint64{16}},
}

// ArcDeviceIDs lists the PCI device IDs of the Arc GPUs hobkeep runs
// models on, sorted.
func ArcDeviceIDs() []string {
	ids := make([]string, 0, len(arcCards))
	for id := range arcCards {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// arcMemory picks the card's memory from the sizes it is sold with: the
// largest that fits in its second PCI BAR (the window onto its memory,
// which with Resizable BAR covers all of it), else the smallest. Guessing
// low only wastes memory; guessing high runs out of it.
func arcMemory(c arcCard, resource string) uint64 {
	bar := barSize(resource, 2)
	got := c.GiB[0]
	for _, g := range c.GiB {
		if g*GiB <= bar {
			got = g
		}
	}
	return got * GiB
}

// GiB is 2^30 bytes.
const GiB = 1 << 30

// barSize reads BAR n's size from a PCI device's sysfs resource file, one
// "start end flags" line of hex numbers per region; 0 if it is not there.
func barSize(resource string, n int) uint64 {
	lines := strings.Split(resource, "\n")
	if n >= len(lines) {
		return 0
	}
	f := strings.Fields(lines[n])
	if len(f) != 3 {
		return 0
	}
	start, err1 := strconv.ParseUint(strings.TrimPrefix(f[0], "0x"), 16, 64)
	end, err2 := strconv.ParseUint(strings.TrimPrefix(f[1], "0x"), 16, 64)
	if err1 != nil || err2 != nil || end <= start {
		return 0
	}
	return end - start + 1
}

// intelUsable says whether the stack can run models on an Intel GPU on
// Linux: through Vulkan, which needs a discrete Arc card hobkeep knows,
// the i915 or xe driver, a render node and an x86-64 machine (the Vulkan
// runtime image is amd64 only). Experimental: not yet run on a real card.
func intelUsable(g GPU, arch string) (bool, string) {
	switch {
	case g.MemoryBytes == 0:
		return false, "only discrete Intel Arc GPUs are supported (integrated graphics share the system RAM and are no faster than the CPU); models will run on the CPU"
	case g.Driver != "i915" && g.Driver != "xe":
		return false, "neither the i915 nor the xe driver is loaded; models will run on the CPU"
	case g.RenderNode == "":
		return false, "no render node in /dev/dri; models will run on the CPU"
	case arch != "amd64":
		return false, "the Vulkan runtime image is x86-64 only; models will run on the CPU"
	}
	return true, ""
}

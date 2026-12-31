package stack

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/hobkeep/hobkeep/internal/bundle"
	"github.com/hobkeep/hobkeep/internal/catalog"
	"github.com/hobkeep/hobkeep/internal/hardware"
	"github.com/hobkeep/hobkeep/internal/models"
	"github.com/hobkeep/hobkeep/internal/recommend"
)

// goarch is replaced in tests.
var goarch = runtime.GOARCH

// renderNodeRE is a DRM render node: the only host devices besides the
// NVIDIA ones a container may get.
var renderNodeRE = regexp.MustCompile(`^/dev/dri/renderD(12[89]|1[3-9][0-9]|2[0-5][0-9])$`)

// RenderNodeOK reports whether path is a DRM render node (doctor allows
// those on the runtime).
func RenderNodeOK(path string) bool { return renderNodeRE.MatchString(path) }

// gpuPick is the GPU models run on. The zero value is the CPU.
type gpuPick struct {
	Name string
	// Vendor is hardware.VendorNVIDIA (CUDA, through CDI), or
	// hardware.VendorAMD or hardware.VendorIntel (Vulkan, through the
	// render nodes).
	Vendor      string
	RenderNodes []string
}

// deviceCheck runs the hobkeep image with one render node attached, as the
// runtime's user, and reports whether it can open it. It is replaced in
// tests.
var deviceCheck = func(ctx context.Context, d Docker, image, user, node string) error {
	_, err := d.Run(ctx, time.Minute, "run", "--rm", "--network", "none", "--read-only", "--cap-drop", "ALL",
		"--security-opt", "no-new-privileges", "--user", user, "--device", node+":"+node+":rw",
		"--label", LabelManaged+"=true", "--", image, "edge", "check-device", node)
	return err
}

// pickGPU returns the GPU models will run on, or the zero gpuPick for the
// CPU. An NVIDIA GPU needs a working driver (hardware detection) and a
// Docker daemon that offers it through CDI; one is preferred to an AMD
// or Intel Arc GPU, which needs its render node to open for the runtime's
// user (image and user: hobkeep's own image runs the check). AMD comes
// before Intel, and one vendor at a time, since a mixed pair is rare and
// untested. When there is a GPU it
// cannot use, it says why: falling back to the CPU silently would look
// like a slow model.
func pickGPU(ctx context.Context, d Docker, out io.Writer, r hardware.Report, image, user string) gpuPick {
	if name := pickNVIDIA(ctx, d, out, r); name != "" {
		return gpuPick{Name: name, Vendor: hardware.VendorNVIDIA}
	}
	if p := pickVulkan(ctx, d, out, r, hardware.VendorAMD, image, user); p.Name != "" {
		return p
	}
	return pickVulkan(ctx, d, out, r, hardware.VendorIntel, image, user)
}

// pickVulkan returns one vendor's GPUs that models run on through Vulkan.
// Experimental: it has not yet been run on a real card.
func pickVulkan(ctx context.Context, d Docker, out io.Writer, r hardware.Report, vendor, image, user string) gpuPick {
	var p gpuPick
	var names []string
	for _, g := range r.GPUs {
		if g.Vendor != vendor {
			continue
		}
		if vendor == hardware.VendorIntel && g.MemoryBytes == 0 {
			continue // integrated graphics: never used, so not worth a note on every laptop
		}
		if !g.Usable {
			fmt.Fprintf(out, "note: %s is not usable (%s)\n", g.Model, g.Reason)
			continue
		}
		if goarch != "amd64" {
			fmt.Fprintf(out, "note: the Vulkan runtime image is amd64 only; models run on the CPU, not on %s\n", g.Model)
			continue
		}
		if !renderNodeRE.MatchString(g.RenderNode) {
			continue
		}
		if err := deviceCheck(ctx, d, image, user, g.RenderNode); err != nil {
			fmt.Fprintf(out, "note: the model runtime cannot open %s (%s), so models run on the CPU.\n"+
				"  sudo hobkeep system install gives it access; see docs/gpu.md\n", g.RenderNode, g.Model)
			continue
		}
		names = append(names, g.Model)
		p.RenderNodes = append(p.RenderNodes, g.RenderNode)
	}
	if len(names) == 0 {
		return gpuPick{}
	}
	p.Name, p.Vendor = strings.Join(names, ", ")+" (Vulkan, experimental)", vendor
	return p
}

// pickNVIDIA returns the names of the NVIDIA GPUs models run on, or "".
func pickNVIDIA(ctx context.Context, d Docker, out io.Writer, r hardware.Report) string {
	var names []string
	for _, g := range r.GPUs {
		if g.Vendor != hardware.VendorNVIDIA {
			continue
		}
		if !g.Usable {
			fmt.Fprintf(out, "note: %s is not usable (%s); models run on the CPU\n", g.Model, g.Reason)
			continue
		}
		names = append(names, g.Model)
	}
	if len(names) == 0 {
		return ""
	}
	name := strings.Join(names, ", ")
	if goarch != "amd64" {
		fmt.Fprintf(out, "note: the NVIDIA runtime image is amd64 only; models run on the CPU, not on %s\n", name)
		return ""
	}
	if !hasCDI(ctx, d, NVIDIADevice) {
		fmt.Fprintf(out, "note: Docker does not offer %s to containers, so models run on the CPU.\n"+
			"  It needs Docker 28.3 or later and the NVIDIA Container Toolkit; see docs/gpu.md\n", name)
		return ""
	}
	return name
}

// hasCDI reports whether the Docker daemon has discovered a CDI device.
// A Docker too old to list devices counts as no.
func hasCDI(ctx context.Context, d Docker, id string) bool {
	b, err := d.Run(ctx, time.Minute, "info", "--format", "{{json .DiscoveredDevices}}")
	if err != nil {
		return false
	}
	var devs []struct {
		Source, ID string
	}
	if json.Unmarshal(bytes.TrimSpace(b), &devs) != nil {
		return false
	}
	for _, dev := range devs {
		if dev.Source == "cdi" && dev.ID == id {
			return true
		}
	}
	return false
}

// tune gives each catalog model the context, GPU layers and KV-cache type
// the recommender worked out for this machine. A file the catalog does not
// describe keeps the small default context, and on a GPU llama.cpp decides
// how many layers fit.
func tune(out io.Writer, root string, r hardware.Report, vendor string, ms []Model) ([]Model, error) {
	if len(ms) == 0 {
		return ms, nil
	}
	gpu := vendor != ""
	// The recommender sees only the GPUs the runtime drives.
	r.GPUs = slices.DeleteFunc(slices.Clone(r.GPUs), func(g hardware.GPU) bool { return !gpu || g.Vendor != vendor })
	cat, _, _, err := bundle.Catalog(root, time.Now())
	if err != nil {
		return nil, err
	}
	in, err := models.LoadInstalled(root)
	if err != nil {
		return nil, err
	}
	ms = slices.Clone(ms)
	for i := range ms {
		m := &ms[i]
		if gpu {
			m.Flags = []string{"--n-gpu-layers", "auto"}
		}
		where := "llama.cpp decides the split"
		if !gpu {
			where = string(recommend.CPU)
		}
		if mod, ok := catalogModel(cat, in, m.File); ok {
			if c, ok := recommend.Settings(r, mod); ok {
				m.Context, m.Flags, where = int(c.Context), c.Flags, string(c.Placement)
			}
		}
		fmt.Fprintf(out, "%s: %s, %d tokens of context\n", m.Name, where, m.Context)
	}
	return ms, nil
}

// catalogModel finds the single-file catalog model a file was installed
// from, matched by name and SHA-256, so a hand-placed file that borrows a
// catalog name gets no catalog settings.
func catalogModel(cat *catalog.Catalog, in models.Installed, file string) (catalog.Model, bool) {
	rec, ok := in[file]
	if !ok {
		return catalog.Model{}, false
	}
	for _, mod := range cat.Models {
		if len(mod.Files) == 1 && mod.Files[0].Name == file && mod.Files[0].SHA256 == rec.SHA256 {
			return mod, true
		}
	}
	return catalog.Model{}, false
}

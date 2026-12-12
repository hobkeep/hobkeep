package stack

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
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

// pickGPU returns the name of the NVIDIA GPU models will run on, or "" for
// the CPU. It needs both a working driver (hardware detection) and a
// Docker daemon that offers the GPU through CDI. When there is a GPU it
// cannot use, it says why: falling back to the CPU silently would look
// like a slow model.
func pickGPU(ctx context.Context, d Docker, out io.Writer, r hardware.Report) string {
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
func tune(out io.Writer, root string, r hardware.Report, gpu bool, ms []Model) ([]Model, error) {
	if len(ms) == 0 {
		return ms, nil
	}
	if gpu {
		// The stack drives NVIDIA GPUs only.
		r.GPUs = slices.DeleteFunc(slices.Clone(r.GPUs), func(g hardware.GPU) bool { return g.Vendor != hardware.VendorNVIDIA })
	} else {
		r.GPUs = nil
	}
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

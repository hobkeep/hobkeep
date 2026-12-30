package stack

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hobkeep/hobkeep/internal/catalog"
	"github.com/hobkeep/hobkeep/internal/hardware"
	"github.com/hobkeep/hobkeep/internal/models"
)

type infoDocker struct {
	devices string
	err     error
}

func (d infoDocker) Run(context.Context, time.Duration, ...string) ([]byte, error) {
	return []byte(d.devices), d.err
}

func TestPickAMDNeedsTheRenderNode(t *testing.T) {
	old, oldCheck := goarch, deviceCheck
	t.Cleanup(func() { goarch, deviceCheck = old, oldCheck })
	goarch = "amd64"
	deviceCheck = func(context.Context, Docker, string, string, string) error { return errors.New("permission denied") }
	var out bytes.Buffer
	amd := hardware.GPU{Vendor: "amd", Model: "RX 7900 XT", Usable: true, RenderNode: "/dev/dri/renderD128"}
	if p := pickGPU(context.Background(), infoDocker{devices: "null"}, &out, hardware.Report{GPUs: []hardware.GPU{amd}}, "img", "0:0"); p.Name != "" ||
		!strings.Contains(out.String(), "cannot open /dev/dri/renderD128") || !strings.Contains(out.String(), "system install") {
		t.Fatalf("%+v %q", p, out.String())
	}
	deviceCheck = func(context.Context, Docker, string, string, string) error { return nil }
	amd.RenderNode = "/dev/dri/card0" // never a card node
	if p := pickGPU(context.Background(), infoDocker{devices: "null"}, &out, hardware.Report{GPUs: []hardware.GPU{amd}}, "img", "0:0"); p.Name != "" {
		t.Fatalf("card node picked: %+v", p)
	}
	amd.RenderNode = "/dev/dri/renderD129"
	p := pickGPU(context.Background(), infoDocker{devices: "null"}, &out, hardware.Report{GPUs: []hardware.GPU{amd}}, "img", "0:0")
	if p.Vendor != hardware.VendorAMD || !slices.Equal(p.RenderNodes, []string{"/dev/dri/renderD129"}) {
		t.Fatalf("%+v", p)
	}
}

func TestPickGPU(t *testing.T) {
	old := goarch
	t.Cleanup(func() { goarch = old })
	const cdi = `[{"Source":"cdi","ID":"nvidia.com/gpu=0"},{"Source":"cdi","ID":"nvidia.com/gpu=all"}]`
	nv := hardware.GPU{Vendor: hardware.VendorNVIDIA, Model: "RTX 5060 Ti", Usable: true}
	noDriver := hardware.GPU{Vendor: hardware.VendorNVIDIA, Model: "RTX 3060", Reason: "no driver"}
	amd := hardware.GPU{Vendor: "amd", Model: "RX 7900 XT", Usable: true, RenderNode: "/dev/dri/renderD128"}
	arc := hardware.GPU{Vendor: hardware.VendorIntel, Model: "Intel Arc B580", MemoryBytes: 12 << 30, Usable: true, RenderNode: "/dev/dri/renderD128"}
	igpu := hardware.GPU{Vendor: hardware.VendorIntel, Model: "Intel GPU (device 0x9bc5)", Reason: "only discrete Intel Arc GPUs are supported"}
	arcNoDriver := hardware.GPU{Vendor: hardware.VendorIntel, Model: "Intel Arc A770", MemoryBytes: 16 << 30, Reason: "neither the i915 nor the xe driver is loaded"}
	oldCheck := deviceCheck
	t.Cleanup(func() { deviceCheck = oldCheck })
	deviceCheck = func(_ context.Context, _ Docker, image, user, node string) error {
		if image != "hobkeep-runtime:x" || user != "0:0" || node != "/dev/dri/renderD128" {
			t.Errorf("check %s %s %s", image, user, node)
		}
		return nil
	}
	for _, tc := range []struct {
		name string
		gpus []hardware.GPU
		d    infoDocker
		arch string
		want string
		note string
	}{
		{"works", []hardware.GPU{nv}, infoDocker{devices: cdi + "\n"}, "amd64", "RTX 5060 Ti", ""},
		{"none", nil, infoDocker{devices: cdi}, "amd64", "", ""},
		{"amd", []hardware.GPU{amd}, infoDocker{devices: cdi}, "amd64", "RX 7900 XT (Vulkan, experimental)", ""},
		{"nvidia first", []hardware.GPU{amd, nv}, infoDocker{devices: cdi}, "amd64", "RTX 5060 Ti", ""},
		{"intel arc", []hardware.GPU{igpu, arc}, infoDocker{devices: cdi}, "amd64", "Intel Arc B580 (Vulkan, experimental)", ""},
		{"amd before intel", []hardware.GPU{arc, amd}, infoDocker{devices: cdi}, "amd64", "RX 7900 XT (Vulkan, experimental)", ""},
		{"integrated intel says nothing", []hardware.GPU{igpu}, infoDocker{devices: cdi}, "amd64", "", ""},
		{"arc unusable", []hardware.GPU{arcNoDriver}, infoDocker{devices: cdi}, "amd64", "", "xe driver"},
		{"arc on arm64", []hardware.GPU{arc}, infoDocker{devices: cdi}, "arm64", "", "amd64 only"},
		{"amd on arm64", []hardware.GPU{amd}, infoDocker{devices: cdi}, "arm64", "", "amd64 only"},
		{"amd unusable", []hardware.GPU{{Vendor: "amd", Model: "RX 580", Reason: "the amdgpu driver is not loaded"}}, infoDocker{devices: cdi}, "amd64", "", "amdgpu"},
		{"no driver", []hardware.GPU{noDriver}, infoDocker{devices: cdi}, "amd64", "", "no driver"},
		{"no toolkit", []hardware.GPU{nv}, infoDocker{devices: "null"}, "amd64", "", "Container Toolkit"},
		{"one GPU is not all", []hardware.GPU{nv}, infoDocker{devices: `[{"Source":"cdi","ID":"nvidia.com/gpu=0"}]`}, "amd64", "", "Container Toolkit"},
		{"old docker", []hardware.GPU{nv}, infoDocker{err: errors.New("can't evaluate field")}, "amd64", "", "Docker 28.3"},
		{"arm64", []hardware.GPU{nv}, infoDocker{devices: cdi}, "arm64", "", "amd64 only"},
	} {
		goarch = tc.arch
		var out bytes.Buffer
		got := pickGPU(context.Background(), tc.d, &out, hardware.Report{GPUs: tc.gpus}, "hobkeep-runtime:x", "0:0").Name
		if got != tc.want || !strings.Contains(out.String(), tc.note) || (tc.note == "" && out.Len() > 0) {
			t.Errorf("%s: %q, output %q", tc.name, got, out.String())
		}
	}
}

func TestTuneWithoutCatalogData(t *testing.T) {
	root := t.TempDir()
	in := []Model{{Name: "mine", File: "mine.gguf", Context: 4096}}
	var out bytes.Buffer
	got, err := tune(&out, root, hardware.Report{}, hardware.VendorNVIDIA, in)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].Context != 4096 || !slices.Equal(got[0].Flags, []string{"--n-gpu-layers", "auto"}) || in[0].Flags != nil {
		t.Fatalf("gpu: %+v", got)
	}
	if got, err = tune(&out, root, hardware.Report{}, "", in); err != nil || got[0].Flags != nil {
		t.Fatalf("cpu: %+v %v", got, err)
	}
}

func TestCatalogModelNeedsTheHash(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "recommend", "testdata", "catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cat catalog.Catalog
	if err := json.Unmarshal(b, &cat); err != nil {
		t.Fatal(err)
	}
	f := cat.Models[0].Files[0]
	if m, ok := catalogModel(&cat, models.Installed{f.Name: {Name: f.Name, SHA256: f.SHA256}}, f.Name); !ok || m.ID != cat.Models[0].ID {
		t.Fatal("not matched")
	}
	if _, ok := catalogModel(&cat, models.Installed{f.Name: {Name: f.Name, SHA256: strings.Repeat("0", 64)}}, f.Name); ok {
		t.Fatal("matched with another hash")
	}
	if _, ok := catalogModel(&cat, models.Installed{}, f.Name); ok {
		t.Fatal("matched a file with no install record")
	}
}

func TestRefuseDockerDesktop(t *testing.T) {
	for in, refused := range map[string]bool{`"Docker Desktop"`: true, `"Debian GNU/Linux 13 (trixie)"`: false} {
		if err := refuseDockerDesktop(context.Background(), infoDocker{devices: in + "\n"}); (err != nil) != refused {
			t.Errorf("%s: %v", in, err)
		}
	}
}

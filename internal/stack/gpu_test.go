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

func TestPickGPU(t *testing.T) {
	old := goarch
	t.Cleanup(func() { goarch = old })
	const cdi = `[{"Source":"cdi","ID":"nvidia.com/gpu=0"},{"Source":"cdi","ID":"nvidia.com/gpu=all"}]`
	nv := hardware.GPU{Vendor: hardware.VendorNVIDIA, Model: "RTX 5060 Ti", Usable: true}
	noDriver := hardware.GPU{Vendor: hardware.VendorNVIDIA, Model: "RTX 3060", Reason: "no driver"}
	amd := hardware.GPU{Vendor: "amd", Model: "RX 7900 XT", Usable: true}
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
		{"amd", []hardware.GPU{amd}, infoDocker{devices: cdi}, "amd64", "", ""},
		{"no driver", []hardware.GPU{noDriver}, infoDocker{devices: cdi}, "amd64", "", "no driver"},
		{"no toolkit", []hardware.GPU{nv}, infoDocker{devices: "null"}, "amd64", "", "Container Toolkit"},
		{"one GPU is not all", []hardware.GPU{nv}, infoDocker{devices: `[{"Source":"cdi","ID":"nvidia.com/gpu=0"}]`}, "amd64", "", "Container Toolkit"},
		{"old docker", []hardware.GPU{nv}, infoDocker{err: errors.New("can't evaluate field")}, "amd64", "", "Docker 28.3"},
		{"arm64", []hardware.GPU{nv}, infoDocker{devices: cdi}, "arm64", "", "amd64 only"},
	} {
		goarch = tc.arch
		var out bytes.Buffer
		got := pickGPU(context.Background(), tc.d, &out, hardware.Report{GPUs: tc.gpus})
		if got != tc.want || !strings.Contains(out.String(), tc.note) || (tc.note == "" && out.Len() > 0) {
			t.Errorf("%s: %q, output %q", tc.name, got, out.String())
		}
	}
}

func TestTuneWithoutCatalogData(t *testing.T) {
	root := t.TempDir()
	in := []Model{{Name: "mine", File: "mine.gguf", Context: 4096}}
	var out bytes.Buffer
	got, err := tune(&out, root, hardware.Report{}, true, in)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].Context != 4096 || !slices.Equal(got[0].Flags, []string{"--n-gpu-layers", "auto"}) || in[0].Flags != nil {
		t.Fatalf("gpu: %+v", got)
	}
	if got, err = tune(&out, root, hardware.Report{}, false, in); err != nil || got[0].Flags != nil {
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

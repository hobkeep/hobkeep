package doctor

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/hobkeep/hobkeep/internal/hardware"
)

func TestCheckGPU(t *testing.T) {
	ok := hardware.GPU{Vendor: "NVIDIA", Model: "RTX 5060 Ti", Usable: true, Driver: "580.1", CUDAVersion: "13.0"}
	noDriver := hardware.GPU{Vendor: "NVIDIA", Model: "RTX 3060", Reason: "no NVIDIA driver"}
	for _, tc := range []struct {
		name string
		gpus []hardware.GPU
		want Status
		in   string
	}{
		{"none", nil, Skip, "CPU"},
		{"usable", []hardware.GPU{ok}, Pass, "CUDA 13.0"},
		{"no driver", []hardware.GPU{noDriver}, Warn, "run on the CPU"},
		{"mixed", []hardware.GPU{ok, noDriver}, Warn, "not usable"},
	} {
		r := CheckGPU(tc.gpus)
		if r.Status != tc.want || !strings.Contains(r.Detail, tc.in) {
			t.Errorf("%s: %+v", tc.name, r)
		}
		if r.Status == Warn && !strings.Contains(r.Fix, "NVIDIA driver") {
			t.Errorf("%s: fix %q", tc.name, r.Fix)
		}
	}
}

type platWSL struct {
	out string
	err error
}

func (w platWSL) Run(context.Context, ...string) ([]byte, error) { return []byte(w.out), w.err }

type platPS struct {
	out string
	err error
}

func (p platPS) Run(context.Context, string) ([]byte, error) { return []byte(p.out), p.err }

func TestCheckWindows(t *testing.T) {
	ctx := context.Background()
	rs := CheckWindows(ctx, platWSL{out: "Ubuntu\nhobkeep\n"}, platPS{out: "Block"})
	if len(rs) != 2 || rs[0].Status != Pass || rs[1].Status != Pass {
		t.Fatalf("%+v", rs)
	}
	rs = CheckWindows(ctx, platWSL{out: "Ubuntu\n"}, platPS{out: "Allow"})
	if rs[0].Status != Warn || !strings.Contains(rs[0].Fix, "wsl install") || rs[1].Status != Warn || !strings.Contains(rs[1].Fix, "block-inbound") {
		t.Fatalf("%+v", rs)
	}
	rs = CheckWindows(ctx, platWSL{err: errors.New("wsl not found")}, platPS{err: errors.New("boom")})
	if rs[0].Status != Warn || rs[1].Status != Warn {
		t.Fatalf("%+v", rs)
	}
}

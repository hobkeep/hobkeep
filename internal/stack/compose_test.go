package stack

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hobkeep/hobkeep/internal/edge"
	"github.com/hobkeep/hobkeep/internal/home"
)

var update = flag.Bool("update", false, "rewrite golden files")

func testParams(t *testing.T) Params {
	t.Helper()
	lock, err := LoadLock()
	if err != nil {
		t.Fatal(err)
	}
	return Params{
		Layout:       home.At("/home/user/.local/share/hobkeep"),
		Lock:         lock,
		RuntimeImage: "hobkeep-runtime:0123456789ab",
		User:         "1000:1000",
		Subnet:       DefaultSubnet,
		Port:         7000,
		Models:       []Model{{Name: "smollm2-135m", File: "smollm2-135m.gguf", Context: 2048}},
		AdminEmail:   "admin@hobkeep.localhost",
	}
}

// linuxPaths skips tests that compare host paths. The stack only runs where
// Docker does: on Linux, and on Windows inside the hobkeep WSL distro, so
// the generator always sees Linux paths.
func linuxPaths(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Compose host paths are Linux paths; on Windows the stack is generated inside WSL")
	}
}

func TestGolden(t *testing.T) {
	linuxPaths(t)
	for _, tc := range []struct {
		name      string
		bootstrap bool
		nvidia    bool
		dash      bool
		amd       bool
	}{{"steady", false, false, false, false}, {"bootstrap", true, false, true, false}, {"nvidia", false, true, false, false}, {"dashboards", false, false, true, false}, {"amd", false, false, false, true}} {
		t.Run(tc.name, func(t *testing.T) {
			p := testParams(t)
			p.Bootstrap, p.Dashboards = tc.bootstrap, tc.dash
			if p.NVIDIA = tc.nvidia; tc.nvidia {
				p.Models[0].Flags = []string{"--n-gpu-layers", "999", "--flash-attn", "on", "--cache-type-k", "q8_0", "--cache-type-v", "q8_0"}
			}
			if tc.amd {
				p.RenderNodes = []string{"/dev/dri/renderD128"}
			}
			f, err := Generate(p)
			if err != nil {
				t.Fatal(err)
			}
			files := map[string][]byte{"compose.json": f.Compose, "llama-swap.json": f.Runtime, "dns.json": f.DNS, "edge.json": f.Edge}
			maps.Copy(files, f.Extra)
			for name, got := range files {
				path := filepath.Join("testdata", "golden", tc.name, name)
				if *update {
					_ = os.MkdirAll(filepath.Dir(path), 0o755)
					if err := os.WriteFile(path, got, 0o644); err != nil { // #nosec G306 -- test fixture
						t.Fatal(err)
					}
					continue
				}
				want, err := os.ReadFile(path) // #nosec G304 -- test fixture
				if err != nil {
					t.Fatalf("%v (run with -update)", err)
				}
				if !bytes.Equal(got, want) {
					t.Errorf("%s differs from %s (run with -update and review the diff)", name, path)
				}
			}
		})
	}
}

// TestBaseline enforces the container baseline on the generated file, so
// no future change to the generator can quietly weaken it.
func TestBaseline(t *testing.T) {
	linuxPaths(t)
	for _, tc := range []struct{ bootstrap, nvidia, amd bool }{{false, false, false}, {true, false, false}, {false, true, false}, {true, true, false}, {false, false, true}} {
		bootstrap := tc.bootstrap
		p := testParams(t)
		p.Bootstrap, p.NVIDIA = bootstrap, tc.nvidia
		if tc.amd {
			p.RenderNodes = []string{"/dev/dri/renderD128", "/dev/dri/renderD129"}
		}
		f, err := Generate(p)
		if err != nil {
			t.Fatal(err)
		}
		var c struct {
			Services map[string]map[string]any `json:"services"`
			Networks map[string]map[string]any `json:"networks"`
		}
		if err := json.Unmarshal(f.Compose, &c); err != nil {
			t.Fatal(err)
		}
		if _, ok := c.Services[ServiceEdge]; ok == bootstrap {
			t.Fatalf("bootstrap=%v: edge present=%v", bootstrap, ok)
		}
		if c.Networks[NetCore]["internal"] != true {
			t.Fatal("core network is not internal")
		}
		for name, s := range c.Services {
			fail := func(msg string, args ...any) { t.Errorf("%s: "+msg, append([]any{name}, args...)...) }
			if s["user"] != p.User {
				fail("user %v", s["user"])
			}
			if s["read_only"] != true {
				fail("root filesystem is writable")
			}
			if caps, _ := s["cap_drop"].([]any); len(caps) != 1 || caps[0] != "ALL" {
				fail("cap_drop %v", s["cap_drop"])
			}
			if _, ok := s["cap_add"]; ok {
				fail("cap_add present")
			}
			if so, _ := s["security_opt"].([]any); !slices.Contains(so, any("no-new-privileges:true")) {
				fail("no-new-privileges missing")
			}
			for _, k := range []string{"privileged", "network_mode", "pid", "ipc", "userns_mode", "gpus", "deploy", "runtime"} {
				if _, ok := s[k]; ok {
					fail("%s set", k)
				}
			}
			// The GPU goes to the runtime, through CDI or as render nodes
			// only (no "m": no mknod), and nowhere else.
			devs, _ := s["devices"].([]any)
			switch {
			case name != ServiceRuntime || (!tc.nvidia && !tc.amd):
				if len(devs) > 0 {
					fail("devices %v", devs)
				}
			case tc.nvidia:
				if len(devs) != 1 || devs[0] != NVIDIADevice {
					fail("devices %v", devs)
				}
			case tc.amd:
				if len(devs) != 2 || devs[0] != "/dev/dri/renderD128:/dev/dri/renderD128:rw" || devs[1] != "/dev/dri/renderD129:/dev/dri/renderD129:rw" {
					fail("devices %v", devs)
				}
			}
			img, _ := s["image"].(string)
			if img != p.RuntimeImage && !strings.Contains(img, "@sha256:") {
				fail("image %q is not pinned by digest", img)
			}
			if ports, ok := s["ports"].([]any); ok {
				if name != ServiceEdge || len(ports) != 1 || !strings.HasPrefix(ports[0].(string), "127.0.0.1:") {
					fail("ports %v", ports)
				}
			}
			vols, _ := s["volumes"].([]any)
			for _, v := range vols {
				src := strings.SplitN(v.(string), ":", 2)[0]
				if strings.Contains(src, "docker.sock") || !strings.HasPrefix(src, p.Layout.Root+"/") {
					fail("mount outside the hobkeep directory: %s", v)
				}
				if strings.HasSuffix(src, "/models") && !strings.HasSuffix(v.(string), ":ro") {
					fail("models mounted writable")
				}
			}
			if name != ServiceDNS {
				if dns, _ := s["dns"].([]any); len(dns) != 1 || dns[0] != "10.213.0.53" {
					fail("not using hobkeep-dns: %v", s["dns"])
				}
			}
		}
	}
}

func TestGenerateRejects(t *testing.T) {
	for name, mut := range map[string]func(*Params){
		"subnet /16":    func(p *Params) { p.Subnet = netip.MustParsePrefix("10.213.0.0/16") },
		"ipv6 subnet":   func(p *Params) { p.Subnet = netip.MustParsePrefix("fd00::/120") },
		"low port":      func(p *Params) { p.Port = 80 },
		"root user str": func(p *Params) { p.User = "root" },
		"model path":    func(p *Params) { p.Models = []Model{{Name: "x", File: "../etc/passwd.gguf", Context: 2048}} },
		"model flag":    func(p *Params) { p.Models = []Model{{Name: "x", File: "a.gguf --rpc evil", Context: 2048}} },
		"gpu flag":      func(p *Params) { p.Models[0].Flags = []string{"--n-gpu-layers", "9; --rpc evil"} },
		"flag path":     func(p *Params) { p.Models[0].Flags = []string{"--log-file", "x"} },
		"dup model":     func(p *Params) { p.Models = append(p.Models, p.Models[0]) },
	} {
		p := testParams(t)
		mut(&p)
		if _, err := Generate(p); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestLockPinned(t *testing.T) {
	l, err := LoadLock()
	if err != nil {
		t.Fatal(err)
	}
	for name, im := range l.Images {
		if _, err := time.Parse("2006-01-02", im.Created); err != nil {
			t.Errorf("%s: created %q", name, im.Created)
		}
		if !strings.Contains(im.Ref, "@sha256:") {
			t.Errorf("%s not pinned", name)
		}
	}
}

func TestScanModels(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"b-model.gguf", "a.gguf", "notes.txt", "bad name.gguf", ".hidden.gguf"} {
		_ = os.WriteFile(filepath.Join(dir, n), nil, 0o600)
	}
	_ = os.Symlink("/etc/passwd", filepath.Join(dir, "link.gguf"))
	ms, err := ScanModels(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != 2 || ms[0].Name != "a" || ms[1].Name != "b-model" {
		t.Fatalf("%+v", ms)
	}
}

// With a native runtime there is no runtime container, and the edge gets
// the link token and refuses to work while it has a way out.
func TestNative(t *testing.T) {
	linuxPaths(t)
	p := testParams(t)
	p.Native = true
	f, err := Generate(p)
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		Services map[string]map[string]any `json:"services"`
	}
	if err := json.Unmarshal(f.Compose, &c); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.Services[ServiceRuntime]; ok {
		t.Fatal("runtime container with a native runtime")
	}
	e := c.Services[ServiceEdge]
	if !strings.Contains(fmt.Sprint(e["volumes"]), ":/run/secrets/edge-link-token:ro") || strings.Contains(fmt.Sprint(e["depends_on"]), ServiceRuntime) {
		t.Fatalf("edge: %v %v", e["volumes"], e["depends_on"])
	}
	var ec edge.Config
	if err := json.Unmarshal(f.Edge, &ec); err != nil {
		t.Fatal(err)
	}
	if !ec.RequireOffline || ec.LinkTokenFile != "/run/secrets/edge-link-token" {
		t.Fatalf("edge config: %+v", ec)
	}
	p.NVIDIA = true
	if _, err := Generate(p); err == nil {
		t.Fatal("native with NVIDIA accepted")
	}
	p.NVIDIA, p.RenderNodes = false, []string{"/dev/dri/renderD128"}
	if _, err := Generate(p); err == nil {
		t.Fatal("native with render nodes accepted")
	}
	p.Native = false
	for _, bad := range []string{"/dev/dri/card0", "/dev/mem", "/dev/dri/renderD128:/dev/mem", "/dev/dri/renderD12"} {
		p.RenderNodes = []string{bad}
		if _, err := Generate(p); err == nil {
			t.Errorf("render node %q accepted", bad)
		}
	}
	p.NVIDIA, p.RenderNodes = true, []string{"/dev/dri/renderD128"}
	if _, err := Generate(p); err == nil {
		t.Error("NVIDIA and AMD together accepted")
	}
}

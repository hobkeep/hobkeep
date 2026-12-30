package doctor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hobkeep/hobkeep/internal/home"
	"github.com/hobkeep/hobkeep/internal/stack"
	"github.com/hobkeep/hobkeep/internal/wsl"
)

// good is a container as hobkeep runs it.
const good = `{"Name":"/%s","Config":{"Image":"%s","User":"10001:10001","Env":%s},
"HostConfig":{"CapDrop":["ALL"],"ReadonlyRootfs":true,"SecurityOpt":["no-new-privileges:true"],"NetworkMode":"hobkeep_core","PortBindings":%s},
"State":{"Running":true},"NetworkSettings":{"Networks":{"hobkeep_core":{"IPAddress":"10.213.0.53"}}}}`

func webuiEnv() string {
	var env []string
	for k, v := range Telemetry {
		env = append(env, k+"="+v)
	}
	b, _ := json.Marshal(env)
	return string(b)
}

func stackContainers(t *testing.T, edit func(name string, c map[string]any)) []Container {
	t.Helper()
	var cs []Container
	for _, n := range []string{stack.ServiceDNS, stack.ServiceRuntime, stack.ServiceWebUI, stack.ServiceEdge} {
		img, env, ports := "ghcr.io/x/y:1@sha256:"+strings.Repeat("a", 64), "[]", "{}"
		switch n {
		case stack.ServiceDNS, stack.ServiceEdge:
			img = "hobkeep-runtime:0123456789ab"
		case stack.ServiceWebUI:
			env = webuiEnv()
		}
		if n == stack.ServiceEdge {
			ports = `{"7300/tcp":[{"HostIp":"127.0.0.1","HostPort":"7300"}]}`
		}
		raw := []byte(sprintf(good, n, img, env, ports))
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		if edit != nil {
			edit(n, m)
		}
		raw, _ = json.Marshal(m)
		var c Container
		if err := json.Unmarshal(raw, &c); err != nil {
			t.Fatal(err)
		}
		cs = append(cs, c)
	}
	return cs
}

func sprintf(f string, a ...string) string {
	for _, s := range a {
		f = strings.Replace(f, "%s", s, 1)
	}
	return f
}

func byID(rs []Result) map[string]Result {
	m := map[string]Result{}
	for _, r := range rs {
		m[r.ID] = r
	}
	return m
}

func TestCheckContainersGood(t *testing.T) {
	for _, rootless := range []bool{true, false} {
		for id, r := range byID(CheckContainers(stackContainers(t, nil), rootless)) {
			if r.Status != Pass {
				t.Errorf("rootless=%v %s: %+v", rootless, id, r)
			}
		}
	}
}

func TestCheckContainersAllowsTheGPUOnTheRuntime(t *testing.T) {
	cs := stackContainers(t, func(n string, m map[string]any) {
		if n == stack.ServiceRuntime {
			m["HostConfig"].(map[string]any)["DeviceRequests"] = []map[string]any{{"Driver": "cdi", "DeviceIDs": []string{stack.NVIDIADevice}}}
		}
	})
	if r := byID(CheckContainers(cs, true))["containers"]; r.Status != Pass {
		t.Fatalf("%+v", r)
	}
}

func TestCheckContainersAMD(t *testing.T) {
	cs := stackContainers(t, func(n string, m map[string]any) {
		if n == stack.ServiceRuntime {
			m["HostConfig"].(map[string]any)["Devices"] = []map[string]string{{"PathOnHost": "/dev/dri/renderD128", "PathInContainer": "/dev/dri/renderD128", "CgroupPermissions": "rw"}}
		}
	})
	if r := byID(CheckContainers(cs, true))["containers"]; r.Status != Pass {
		t.Fatalf("%+v", r)
	}
}

func TestCheckContainersBad(t *testing.T) {
	hc := func(n string, m map[string]any) map[string]any { return m["HostConfig"].(map[string]any) }
	for _, tc := range []struct {
		name, id, want string
		rootless       bool
		edit           func(n string, m map[string]any)
	}{
		{"privileged", "containers", "privileged", true, func(n string, m map[string]any) { hc(n, m)["Privileged"] = true }},
		{"cap add", "containers", "adds capabilities", true, func(n string, m map[string]any) { hc(n, m)["CapAdd"] = []string{"NET_ADMIN"} }},
		{"no cap drop", "containers", "does not drop all", true, func(n string, m map[string]any) { hc(n, m)["CapDrop"] = []string{"NET_RAW"} }},
		{"host network", "containers", "host's network", true, func(n string, m map[string]any) { hc(n, m)["NetworkMode"] = "host" }},
		{"host pid", "containers", "host's pid", true, func(n string, m map[string]any) { hc(n, m)["PidMode"] = "host" }},
		{"writable root", "containers", "writable", true, func(n string, m map[string]any) { hc(n, m)["ReadonlyRootfs"] = false }},
		{"nnp false", "containers", "no-new-privileges", true, func(n string, m map[string]any) { hc(n, m)["SecurityOpt"] = []string{"no-new-privileges:false"} }},
		{"docker socket", "containers", "Docker socket", true, func(n string, m map[string]any) {
			hc(n, m)["Binds"] = []string{"/var/run/docker.sock:/var/run/docker.sock"}
		}},
		{"host device", "containers", "host device /dev/kvm", true, func(n string, m map[string]any) {
			hc(n, m)["Devices"] = []map[string]string{{"PathOnHost": "/dev/kvm"}}
		}},
		{"render node elsewhere", "containers", "open-webui: has host device /dev/dri/renderD128", true, func(n string, m map[string]any) {
			if n == stack.ServiceWebUI {
				hc(n, m)["Devices"] = []map[string]string{{"PathOnHost": "/dev/dri/renderD128", "PathInContainer": "/dev/dri/renderD128", "CgroupPermissions": "rw"}}
			}
		}},
		{"card node on the runtime", "containers", "host device /dev/dri/card0", true, func(n string, m map[string]any) {
			if n == stack.ServiceRuntime {
				hc(n, m)["Devices"] = []map[string]string{{"PathOnHost": "/dev/dri/card0", "PathInContainer": "/dev/dri/card0", "CgroupPermissions": "rw"}}
			}
		}},
		{"render node with mknod", "containers", "host device /dev/dri/renderD128", true, func(n string, m map[string]any) {
			if n == stack.ServiceRuntime {
				hc(n, m)["Devices"] = []map[string]string{{"PathOnHost": "/dev/dri/renderD128", "PathInContainer": "/dev/dri/renderD128", "CgroupPermissions": "rwm"}}
			}
		}},
		{"render node moved", "containers", "host device /dev/dri/renderD128", true, func(n string, m map[string]any) {
			if n == stack.ServiceRuntime {
				hc(n, m)["Devices"] = []map[string]string{{"PathOnHost": "/dev/dri/renderD128", "PathInContainer": "/dev/kvm", "CgroupPermissions": "rw"}}
			}
		}},
		{"GPU on the web UI", "containers", "open-webui: has device cdi", true, func(n string, m map[string]any) {
			if n == stack.ServiceWebUI {
				hc(n, m)["DeviceRequests"] = []map[string]any{{"Driver": "cdi", "DeviceIDs": []string{stack.NVIDIADevice}}}
			}
		}},
		{"other device on the runtime", "containers", "llama-swap: has device cdi", true, func(n string, m map[string]any) {
			if n == stack.ServiceRuntime {
				hc(n, m)["DeviceRequests"] = []map[string]any{{"Driver": "cdi", "DeviceIDs": []string{"vendor.com/net=all"}}}
			}
		}},
		{"unpinned image", "containers", "not pinned", true, func(n string, m map[string]any) {
			if n == stack.ServiceWebUI {
				m["Config"].(map[string]any)["Image"] = "ghcr.io/open-webui/open-webui:main"
			}
		}},
		{"root under rootful", "containers", "runs as root", false, func(n string, m map[string]any) { m["Config"].(map[string]any)["User"] = "" }},
		{"port on all addresses", "ports", "all addresses", true, func(n string, m map[string]any) {
			if n == stack.ServiceEdge {
				hc(n, m)["PortBindings"] = map[string]any{"7300/tcp": []map[string]string{{"HostIp": "", "HostPort": "7300"}}}
			}
		}},
		{"port on LAN", "ports", "0.0.0.0", true, func(n string, m map[string]any) {
			hc(n, m)["PortBindings"] = map[string]any{"80/tcp": []map[string]string{{"HostIp": "0.0.0.0", "HostPort": "80"}}}
		}},
		{"telemetry on", "telemetry", "ANONYMIZED_TELEMETRY is unset", true, func(n string, m map[string]any) {
			if n == stack.ServiceWebUI {
				m["Config"].(map[string]any)["Env"] = []string{"DO_NOT_TRACK=true"}
			}
		}},
	} {
		r := byID(CheckContainers(stackContainers(t, tc.edit), tc.rootless))[tc.id]
		if r.Status != Fail || !strings.Contains(r.Detail, tc.want) || r.Fix == "" {
			t.Errorf("%s: %+v", tc.name, r)
		}
	}
	// Root inside rootless Docker maps to the unprivileged host user.
	cs := stackContainers(t, func(_ string, m map[string]any) { m["Config"].(map[string]any)["User"] = "0:0" })
	if r := byID(CheckContainers(cs, true))["containers"]; r.Status != Pass {
		t.Errorf("0:0 under rootless: %+v", r)
	}
}

func TestCheckNetworks(t *testing.T) {
	okIngress := map[string]string{"com.docker.network.bridge.enable_ip_masquerade": "false", "com.docker.network.bridge.host_binding_ipv4": "127.0.0.1"}
	if r := CheckNetworks([]Network{{Name: stack.NetCore, Internal: true}, {Name: stack.NetIngress, Options: okIngress}}); r.Status != Pass {
		t.Errorf("good: %+v", r)
	}
	for name, ns := range map[string][]Network{
		"core not internal": {{Name: stack.NetCore}, {Name: stack.NetIngress, Options: okIngress}},
		"masquerade":        {{Name: stack.NetCore, Internal: true}, {Name: stack.NetIngress, Options: map[string]string{"com.docker.network.bridge.host_binding_ipv4": "127.0.0.1"}}},
		"missing ingress":   {{Name: stack.NetCore, Internal: true}},
	} {
		if r := CheckNetworks(ns); r.Status != Fail {
			t.Errorf("%s: %+v", name, r)
		}
	}
}

func TestEvaluateProbe(t *testing.T) {
	blocked, _ := json.Marshal([]ProbeAttempt{{Target: "tcp 1.1.1.1:443", Error: "network unreachable"}, {Target: "resolve example.com", Error: "no such host"}})
	if r := EvaluateProbe(stack.NetCore, blocked); r.Status != Pass {
		t.Errorf("blocked: %+v", r)
	}
	leak, _ := json.Marshal([]ProbeAttempt{{Target: "tcp 1.1.1.1:443", Reached: true}, {Target: "resolve example.com"}})
	if r := EvaluateProbe(stack.NetCore, leak); r.Status != Fail || !strings.Contains(r.Detail, "1.1.1.1") {
		t.Errorf("leak: %+v", r)
	}
	for _, junk := range []string{"", "[]", "not json"} {
		if r := EvaluateProbe(stack.NetCore, []byte(junk)); r.Status != Warn {
			t.Errorf("%q: %+v", junk, r)
		}
	}
}

func TestProbeRuns(t *testing.T) {
	// Not a security assertion (the test machine may be online): the probe
	// makes every attempt and reports each.
	if testing.Short() {
		t.Skip("network")
	}
	as := Probe(context.Background(), 200*time.Millisecond)
	if len(as) != len(ProbeTargets) {
		t.Fatalf("%+v", as)
	}
}

func TestUDPDNSAgainstLocalServer(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	go func() {
		buf := make([]byte, 512)
		n, addr, err := pc.ReadFrom(buf)
		if err == nil {
			_, _ = pc.WriteTo(buf[:n], addr) // echo is a reply with the same id
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := udpDNS(ctx, pc.LocalAddr().String()); err != nil {
		t.Fatal(err)
	}
}

// fakeDocker answers the docker commands the checks run.
type fakeDocker struct {
	rootless   bool
	containers []Container
	networks   []Network
	probe      []byte
	ran        [][]string
}

func (f *fakeDocker) Run(_ context.Context, _ time.Duration, args ...string) ([]byte, error) {
	f.ran = append(f.ran, args)
	switch args[0] {
	case "info":
		if f.rootless {
			return []byte(`["name=seccomp,profile=builtin","name=rootless","name=cgroupns"]`), nil
		}
		return []byte(`["name=seccomp,profile=builtin"]`), nil
	case "ps":
		var names []string
		for _, c := range f.containers {
			names = append(names, c.name())
		}
		return []byte(strings.Join(names, "\n")), nil
	case "inspect":
		return json.Marshal(f.containers)
	case "network":
		return json.Marshal(f.networks)
	case "run":
		return f.probe, nil
	}
	return nil, errors.New("unexpected " + args[0])
}

func TestRunWithDocker(t *testing.T) {
	root := filepath.Join(t.TempDir(), "hobkeep")
	for _, d := range append([]string{root}, home.At(root).Subdirs()...) {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(home.At(root).Secrets, "k"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	blocked, _ := json.Marshal([]ProbeAttempt{{Target: "tcp 1.1.1.1:443", Error: "unreachable"}})
	fd := &fakeDocker{
		rootless:   true,
		containers: stackContainers(t, nil),
		networks: []Network{{Name: stack.NetCore, Internal: true}, {Name: stack.NetIngress, Options: map[string]string{
			"com.docker.network.bridge.enable_ip_masquerade": "false", "com.docker.network.bridge.host_binding_ipv4": "127.0.0.1"}}},
		probe: blocked,
	}
	rep := Run(context.Background(), Env{Root: root, Docker: fd, WSLConf: func() ([]byte, error) { return wsl.Conf(), nil }})
	rs := byID(rep.Results)
	for _, id := range []string{"home", "docker", "containers", "ports", "telemetry", "networks", "egress", "wsl"} {
		if rs[id].Status != Pass {
			t.Errorf("%s: %+v", id, rs[id])
		}
	}
	if runtime.GOOS != "windows" && rs["secrets"].Status != Pass {
		t.Errorf("secrets: %+v", rs["secrets"])
	}
	if rep.Failed() {
		t.Error("failed")
	}
	// The probe ran on both networks with the stack's baseline.
	var probes []string
	for _, a := range fd.ran {
		if a[0] == "run" {
			probes = append(probes, strings.Join(a, " "))
		}
	}
	if len(probes) != 2 || !strings.Contains(probes[0], "--network hobkeep_core") || !strings.Contains(probes[1], "--network hobkeep_ingress") {
		t.Fatalf("probes: %q", probes)
	}
	joined := probes[1]
	for _, want := range []string{"--dns 10.213.0.53", "--cap-drop ALL", "--read-only", "no-new-privileges:true", "hobkeep-runtime:0123456789ab doctor probe-egress"} {
		if !strings.Contains(joined, want) {
			t.Errorf("probe args lack %q: %s", want, joined)
		}
	}

	// Skipping the probe; then a leak.
	fd.ran = nil
	if r := byID(Run(context.Background(), Env{Root: root, Docker: fd, SkipEgress: true}).Results)["egress"]; r.Status != Skip {
		t.Errorf("skip: %+v", r)
	}
	fd.probe, _ = json.Marshal([]ProbeAttempt{{Target: "tcp 8.8.8.8:443", Reached: true}})
	if rep := Run(context.Background(), Env{Root: root, Docker: fd}); !rep.Failed() {
		t.Error("a leak did not fail the report")
	}
	// No stack: container checks skip.
	if r := byID(Run(context.Background(), Env{Root: root, Docker: &fakeDocker{}}).Results)["containers"]; r.Status != Skip {
		t.Errorf("no stack: %+v", r)
	}
}

func TestCheckHomeAndSecrets(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("file modes")
	}
	root := filepath.Join(t.TempDir(), "hobkeep")
	sec := home.At(root).Secrets
	if err := os.MkdirAll(sec, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Dir(sec), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sec, "k"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	rs := byID(checkHome(root))
	if rs["home"].Status != Pass || rs["secrets"].Status != Fail || !strings.Contains(rs["secrets"].Detail, "k has mode") {
		t.Errorf("%+v", rs)
	}
	if err := os.Chmod(sec, 0o755); err != nil {
		t.Fatal(err)
	}
	if r := byID(checkHome(root))["home"]; r.Status != Fail {
		t.Errorf("wide secrets dir: %+v", r)
	}
	if r := checkHome(filepath.Join(t.TempDir(), "none"))[0]; r.Status != Skip {
		t.Errorf("missing: %+v", r)
	}
}

func TestCheckWSL(t *testing.T) {
	if r := checkWSL(nil); r.Status != Skip {
		t.Error(r)
	}
	if r := checkWSL(func() ([]byte, error) { return nil, os.ErrNotExist }); r.Status != Warn {
		t.Error(r)
	}
	if r := checkWSL(func() ([]byte, error) { return wsl.Conf(), nil }); r.Status != Pass {
		t.Error(r)
	}
}

func TestCheckSocket(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix sockets")
	}
	dir, err := os.MkdirTemp("", "hk")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "e.sock")
	if r := CheckSocket(p); r.Status != Skip {
		t.Errorf("absent: %+v", r)
	}
	ln, err := net.Listen("unix", p)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	_ = os.Chmod(p, 0o600)
	if r := CheckSocket(p); r.Status != Pass {
		t.Errorf("private: %+v", r)
	}
	_ = os.Chmod(p, 0o666)
	if r := CheckSocket(p); r.Status != Fail {
		t.Errorf("world socket: %+v", r)
	}
	_ = os.Chmod(p, 0o660)
	_ = os.Chmod(dir, 0o770)
	if r := CheckSocket(p); r.Status != Fail {
		t.Errorf("group-writable dir: %+v", r)
	}
	_ = os.Chmod(dir, 0o750)
	if r := CheckSocket(p); r.Status != Pass {
		t.Errorf("service layout: %+v", r)
	}
}

// leakyIngress is a Docker whose ingress network has a way out, like Docker
// Desktop's.
type leakyIngress struct{ networks []string }

func (d *leakyIngress) Run(_ context.Context, _ time.Duration, args ...string) ([]byte, error) {
	n := args[slices.Index(args, "--network")+1]
	d.networks = append(d.networks, n)
	return fmt.Appendf(nil, `[{"target":"tcp 1.1.1.1:443","reached":%t}]`, n == stack.NetIngress), nil
}

func TestProbeCoversTheEdgesNetwork(t *testing.T) {
	var dns Container
	dns.Name = "/" + stack.ServiceDNS
	dns.Config.Image = "hobkeep-runtime:x"
	if err := json.Unmarshal([]byte(`{"Networks":{"`+stack.NetCore+`":{"IPAddress":"10.213.0.53"}}}`), &dns.NetworkSettings); err != nil {
		t.Fatal(err)
	}
	d := &leakyIngress{}
	r := probeEgress(context.Background(), d, []Container{dns}, false)
	if r.Status != Fail || !strings.Contains(r.Detail, stack.NetIngress) || len(d.networks) != 2 {
		t.Errorf("%+v after %q", r, d.networks)
	}
	// With native models the edge's own namespace is what must hold, and
	// it keeps its resolver.
	d = &leakyIngress{}
	r = probeEgress(context.Background(), d, []Container{dns}, true)
	if r.Status != Pass || !slices.Equal(d.networks, []string{stack.NetCore, "container:" + stack.ServiceEdge}) {
		t.Errorf("native: %+v after %q", r, d.networks)
	}
}

func TestIsolateHelperIsTheOnlyException(t *testing.T) {
	mk := func(name string, cmd []string, caps []string) Container {
		var c Container
		c.Name = "/" + name
		c.Config.Image = "hobkeep-runtime:x"
		c.Config.User = "0:0"
		c.Config.Cmd = cmd
		c.HostConfig.CapAdd = caps
		c.HostConfig.CapDrop = []string{"ALL"}
		c.HostConfig.NetworkMode = "container:abc"
		c.HostConfig.ReadonlyRootfs = true
		c.HostConfig.SecurityOpt = []string{"no-new-privileges:true"}
		return c
	}
	ok := mk(stack.IsolateName+"-1a2b", []string{"edge", "isolate"}, []string{"CAP_NET_ADMIN"})
	if r := CheckContainers([]Container{ok}, false); r[0].Status != Pass {
		t.Errorf("helper: %+v", r[0])
	}
	for _, c := range []Container{
		mk("other", []string{"edge", "isolate"}, []string{"NET_ADMIN"}),
		mk(stack.IsolateName+"-1", []string{"edge", "serve"}, []string{"NET_ADMIN"}),
		mk(stack.IsolateName+"-1", []string{"edge", "isolate"}, []string{"NET_ADMIN", "SYS_ADMIN"}),
	} {
		if r := CheckContainers([]Container{c}, false); r[0].Status != Fail {
			t.Errorf("%s %v %v passed", c.Name, c.Config.Cmd, c.HostConfig.CapAdd)
		}
	}
}

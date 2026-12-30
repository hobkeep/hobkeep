package doctor

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/hobkeep/hobkeep/internal/stack"
)

// Container is the part of docker inspect the checks read.
type Container struct {
	Name   string `json:"Name"`
	Config struct {
		Image  string            `json:"Image"`
		User   string            `json:"User"`
		Env    []string          `json:"Env"`
		Labels map[string]string `json:"Labels"`
		Cmd    []string          `json:"Cmd"`
	} `json:"Config"`
	HostConfig struct {
		Privileged     bool     `json:"Privileged"`
		CapAdd         []string `json:"CapAdd"`
		CapDrop        []string `json:"CapDrop"`
		NetworkMode    string   `json:"NetworkMode"`
		PidMode        string   `json:"PidMode"`
		IpcMode        string   `json:"IpcMode"`
		UsernsMode     string   `json:"UsernsMode"`
		ReadonlyRootfs bool     `json:"ReadonlyRootfs"`
		SecurityOpt    []string `json:"SecurityOpt"`
		Binds          []string `json:"Binds"`
		Devices        []struct {
			PathOnHost        string `json:"PathOnHost"`
			PathInContainer   string `json:"PathInContainer"`
			CgroupPermissions string `json:"CgroupPermissions"`
		} `json:"Devices"`
		DeviceRequests []struct {
			Driver    string   `json:"Driver"`
			DeviceIDs []string `json:"DeviceIDs"`
		} `json:"DeviceRequests"`
		PortBindings map[string][]struct {
			HostIP   string `json:"HostIp"`
			HostPort string `json:"HostPort"`
		} `json:"PortBindings"`
	} `json:"HostConfig"`
	State struct {
		Running bool `json:"Running"`
	} `json:"State"`
	NetworkSettings struct {
		Networks map[string]struct {
			IPAddress string `json:"IPAddress"`
		} `json:"Networks"`
	} `json:"NetworkSettings"`
}

func (c Container) name() string { return strings.TrimPrefix(c.Name, "/") }

// Network is the part of docker network inspect the checks read.
type Network struct {
	Name     string            `json:"Name"`
	Internal bool              `json:"Internal"`
	Options  map[string]string `json:"Options"`
}

// Telemetry is the environment every running Open WebUI must have:
// telemetry, update checks and model auto-downloads off.
var Telemetry = map[string]string{
	"SCARF_NO_ANALYTICS":              "true",
	"DO_NOT_TRACK":                    "true",
	"ANONYMIZED_TELEMETRY":            "false",
	"ENABLE_VERSION_UPDATE_CHECK":     "false",
	"OFFLINE_MODE":                    "true",
	"HF_HUB_OFFLINE":                  "1",
	"ENABLE_COMMUNITY_SHARING":        "false",
	"RAG_EMBEDDING_MODEL_AUTO_UPDATE": "false",
	"RAG_RERANKING_MODEL_AUTO_UPDATE": "false",
	"WHISPER_MODEL_AUTO_UPDATE":       "false",
}

func checkDocker(ctx context.Context, env Env) []Result {
	const id, title = "docker", "Docker is rootless"
	if env.Docker == nil {
		return []Result{result(id, title, Skip, "Docker is not available", "")}
	}
	d := env.Docker
	out, err := d.Run(ctx, 30*time.Second, "info", "--format", "{{json .SecurityOptions}}")
	if err != nil {
		return []Result{result(id, title, Fail, "docker info: "+firstLine(err.Error()), "start Docker (hobkeep's service runs rootless Docker as _hobkeep)")}
	}
	var opts []string
	_ = json.Unmarshal(out, &opts)
	rootless := slices.ContainsFunc(opts, func(s string) bool { return strings.Contains(s, "name=rootless") })
	var res []Result
	switch {
	case rootless:
		res = append(res, result(id, title, Pass, "rootless", ""))
	case env.Native:
		// Docker Desktop: root is the VM's, not the Mac's. Still a weaker
		// wall than rootless Docker, so say what an escape would reach.
		res = append(res, result(id, title, Warn, "Docker Desktop runs containers as root inside its Linux VM; an escape reaches the VM and the folders it shares from this Mac",
			"in Docker Desktop, Settings > Resources > File sharing, share no more than your home folder"))
	default:
		res = append(res, result(id, title, Warn, "Docker runs as root", "a container escape is root on the host; use hobkeep system install (rootless Docker as _hobkeep)"))
	}

	names, err := d.Run(ctx, 30*time.Second, "ps", "--all", "--filter", "label="+stack.LabelManaged+"=true", "--format", "{{.Names}}")
	if err != nil {
		return append(res, result("containers", "containers keep the baseline", Fail, firstLine(err.Error()), ""))
	}
	list := strings.Fields(string(names))
	if len(list) == 0 {
		return append(res,
			result("containers", "containers keep the baseline", Skip, "the stack is not running", ""),
			result("egress", "AI containers cannot reach the internet", Skip, "the stack is not running", ""))
	}
	raw, err := d.Run(ctx, 30*time.Second, append([]string{"inspect", "--type", "container"}, list...)...)
	var cs []Container
	if err == nil {
		err = json.Unmarshal(raw, &cs)
	}
	if err != nil {
		return append(res, result("containers", "containers keep the baseline", Fail, "docker inspect: "+firstLine(err.Error()), ""))
	}
	res = append(res, CheckContainers(cs, rootless)...)

	nraw, err := d.Run(ctx, 30*time.Second, "network", "inspect", stack.NetCore, stack.NetIngress)
	var ns []Network
	if err == nil {
		err = json.Unmarshal(nraw, &ns)
	}
	if err != nil {
		res = append(res, result("networks", "networks are isolated", Fail, "docker network inspect: "+firstLine(err.Error()), "hobkeep up recreates them"))
	} else {
		res = append(res, CheckNetworks(ns))
	}
	if env.SkipEgress {
		return append(res, result("egress", "AI containers cannot reach the internet", Skip, "--skip-egress", ""))
	}
	return append(res, probeEgress(ctx, d, cs, env.Native))
}

// CheckContainers applies the container baseline to the running stack:
// the same rules the compose generator follows, checked on what Docker
// actually runs.
func CheckContainers(cs []Container, rootless bool) []Result {
	var bad, ports, tele []string
	for _, c := range cs {
		n, h := c.name(), c.HostConfig
		add := func(f string, a ...any) { bad = append(bad, n+": "+fmt.Sprintf(f, a...)) }
		helper := isIsolateHelper(c)
		if h.Privileged {
			add("privileged")
		}
		if len(h.CapAdd) > 0 && !helper {
			add("adds capabilities %v", h.CapAdd)
		}
		if !slices.ContainsFunc(h.CapDrop, func(s string) bool { return strings.EqualFold(s, "ALL") || strings.EqualFold(s, "CAP_ALL") }) {
			add("does not drop all capabilities")
		}
		for what, mode := range map[string]string{"network": h.NetworkMode, "pid": h.PidMode, "ipc": h.IpcMode, "userns": h.UsernsMode} {
			if mode == "host" {
				add("shares the host's %s namespace", what)
			}
		}
		for _, dev := range h.Devices {
			// The other device hobkeep attaches: an AMD GPU's render node,
			// to the runtime, at the same path, without mknod.
			if n == stack.ServiceRuntime && stack.RenderNodeOK(dev.PathOnHost) && dev.PathInContainer == dev.PathOnHost && dev.CgroupPermissions == "rw" {
				continue
			}
			add("has host device %s", dev.PathOnHost)
		}
		for _, r := range h.DeviceRequests {
			// The one device hobkeep attaches: the GPU, to the runtime.
			if n != stack.ServiceRuntime || r.Driver != "cdi" || !slices.Equal(r.DeviceIDs, []string{stack.NVIDIADevice}) {
				add("has device %s %v", r.Driver, r.DeviceIDs)
			}
		}
		if !h.ReadonlyRootfs {
			add("root filesystem is writable")
		}
		if !slices.ContainsFunc(h.SecurityOpt, func(s string) bool {
			return strings.HasPrefix(s, "no-new-privileges") && !strings.HasSuffix(s, "false")
		}) {
			add("no-new-privileges is not set")
		}
		switch u := c.Config.User; {
		case u == "" || u == "root" || u == "0" || u == "0:0":
			if !rootless && !helper {
				add("runs as root (user %q) under rootful Docker", u)
			}
		}
		for _, b := range h.Binds {
			if strings.Contains(b, "docker.sock") {
				add("has the Docker socket mounted")
			}
		}
		img := c.Config.Image
		if !strings.Contains(img, "@sha256:") && !strings.HasPrefix(img, "hobkeep-runtime:") {
			add("image %s is not pinned by digest", img)
		}
		for port, bs := range h.PortBindings {
			for _, b := range bs {
				if b.HostIP != "127.0.0.1" && b.HostIP != "::1" {
					ip := b.HostIP
					if ip == "" {
						ip = "all addresses"
					}
					ports = append(ports, fmt.Sprintf("%s: %s published on %s:%s", n, port, ip, b.HostPort))
				}
			}
		}
		if n == stack.ServiceWebUI {
			env := map[string]string{}
			for _, kv := range c.Config.Env {
				if k, v, ok := strings.Cut(kv, "="); ok {
					env[k] = v
				}
			}
			for _, k := range slices.Sorted(maps.Keys(Telemetry)) {
				if !strings.EqualFold(env[k], Telemetry[k]) {
					got := env[k]
					if got == "" {
						got = "unset"
					}
					tele = append(tele, fmt.Sprintf("%s is %s, want %s", k, got, Telemetry[k]))
				}
			}
		}
	}
	var out []Result
	if len(bad) > 0 {
		out = append(out, result("containers", "containers keep the baseline", Fail, joinMax(bad, 4), "something changed the containers outside hobkeep; run hobkeep down and hobkeep up"))
	} else {
		out = append(out, result("containers", "containers keep the baseline", Pass, fmt.Sprintf("%d container(s): no privileges, capabilities, host namespaces or writable roots; images pinned", len(cs)), ""))
	}
	if len(ports) > 0 {
		out = append(out, result("ports", "nothing is published beyond loopback", Fail, joinMax(ports, 4), "the stack must be reachable only from this machine; run hobkeep down and hobkeep up"))
	} else {
		out = append(out, result("ports", "nothing is published beyond loopback", Pass, "every published port is on 127.0.0.1", ""))
	}
	if !slices.ContainsFunc(cs, func(c Container) bool { return c.name() == stack.ServiceWebUI }) {
		out = append(out, result("telemetry", "telemetry is off", Skip, "Open WebUI is not running", ""))
	} else if len(tele) > 0 {
		out = append(out, result("telemetry", "telemetry is off", Fail, joinMax(tele, 4), "run hobkeep up to regenerate the configuration"))
	} else {
		out = append(out, result("telemetry", "telemetry is off", Pass, "Open WebUI: analytics, update checks and model auto-downloads off", ""))
	}
	return out
}

// CheckNetworks: the core network has no route out; the ingress network
// does not masquerade and binds loopback.
func CheckNetworks(ns []Network) Result {
	var bad []string
	seen := map[string]bool{}
	for _, n := range ns {
		seen[n.Name] = true
		switch n.Name {
		case stack.NetCore:
			if !n.Internal {
				bad = append(bad, stack.NetCore+" is not internal: containers on it can reach the internet")
			}
		case stack.NetIngress:
			if n.Options["com.docker.network.bridge.enable_ip_masquerade"] != "false" {
				bad = append(bad, stack.NetIngress+" masquerades outbound traffic")
			}
			if n.Options["com.docker.network.bridge.host_binding_ipv4"] != "127.0.0.1" {
				bad = append(bad, stack.NetIngress+" does not bind loopback by default")
			}
		}
	}
	for _, want := range []string{stack.NetCore, stack.NetIngress} {
		if !seen[want] {
			bad = append(bad, want+" is missing")
		}
	}
	if len(bad) > 0 {
		return result("networks", "networks are isolated", Fail, joinMax(bad, 3), "run hobkeep down and hobkeep up")
	}
	return result("networks", "networks are isolated", Pass, stack.NetCore+" internal; "+stack.NetIngress+" loopback-only, no masquerade", "")
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return s
}

// isIsolateHelper reports whether c is the helper that closes hobkeep-edge's
// way out on Docker Desktop: hobkeep's own image running "edge isolate" in
// the edge's network namespace, as root with NET_ADMIN and nothing else.
// Only those two exceptions are made for it; every other rule applies.
func isIsolateHelper(c Container) bool {
	h := c.HostConfig
	caps := slices.Clone(h.CapAdd)
	for i := range caps {
		caps[i] = strings.TrimPrefix(strings.ToUpper(caps[i]), "CAP_")
	}
	return strings.HasPrefix(c.name(), stack.IsolateName+"-") &&
		strings.HasPrefix(c.Config.Image, "hobkeep-runtime:") &&
		slices.Equal(c.Config.Cmd, []string{"edge", "isolate"}) &&
		slices.Equal(caps, []string{"NET_ADMIN"}) &&
		strings.HasPrefix(h.NetworkMode, "container:")
}

package stack

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"

	"github.com/hobkeep/hobkeep/internal/dnsguard"
	"github.com/hobkeep/hobkeep/internal/edge"
	"github.com/hobkeep/hobkeep/internal/home"
	"github.com/hobkeep/hobkeep/internal/secrets"
)

// Compose project and service names.
const (
	Project        = "hobkeep"
	ServiceDNS     = "hobkeep-dns"
	ServiceEdge    = "hobkeep-edge"
	ServiceRuntime = "llama-swap"
	ServiceWebUI   = "open-webui"
	// Only with the dashboards on.
	ServicePrometheus = "hobkeep-prometheus"
	ServiceGrafana    = "hobkeep-grafana"

	NetCore    = "hobkeep_core"
	NetIngress = "hobkeep_ingress"

	LabelManaged = "io.hobkeep.managed"
	LabelClass   = "io.hobkeep.class"
	LabelConfig  = "io.hobkeep.config-hash"

	// imageRuntimeCUDA is the lock entry for the runtime's NVIDIA build,
	// the same llama-swap and llama.cpp versions as the CPU one.
	imageRuntimeCUDA = "llama-swap-cuda"
	// NVIDIADevice is the CDI name for every NVIDIA GPU. CDI works with
	// rootless Docker and gives the container only the GPU device nodes
	// and driver libraries, with no extra capability.
	NVIDIADevice = "nvidia.com/gpu=all"
	// imageRuntimeVulkan is the runtime's Vulkan build, for AMD and Intel
	// Arc GPUs (Mesa's RADV and ANV drivers are in the image); the
	// same llama-swap and llama.cpp versions again.
	imageRuntimeVulkan = "llama-swap-vulkan"

	runtimePort = 8080
	webuiPort   = 8080
)

// Model is one GGUF file the runtime serves.
type Model struct {
	Name    string // API model id
	File    string // file name inside the models dir
	Context int    // context length in tokens
	Threads int    // CPU threads; 0 lets llama.cpp decide
	// Flags are extra llama-server flags from the recommender: GPU layers
	// and KV-cache types.
	Flags []string
}

var modelNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// modelFlags are the llama-server flags a model may carry, and what their
// values may look like. Nothing else reaches the command line.
var modelFlags = []string{"--n-gpu-layers", "--cpu-moe", "--flash-attn", "--cache-type-k", "--cache-type-v"}
var modelFlagValueRE = regexp.MustCompile(`^[a-z0-9_]{1,20}$`)
var modelFileRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,200}\.gguf$`)

// Params is everything the generator needs. It is pure data, so the output
// is deterministic and golden-testable.
type Params struct {
	Layout       home.Layout
	Lock         *Lock
	RuntimeImage string // hobkeep's own image (edge, dns), built locally
	// User is the container user. Under rootless Docker it is "0:0",
	// which maps to the unprivileged host user; under rootful Docker
	// (development and CI only) it is the host user's uid:gid. Either way
	// every container runs as the host user, with no capabilities.
	User string
	// Subnet is hobkeep_core's /24. The resolver takes .53.
	Subnet netip.Prefix
	Port   int
	Models []Model
	// NVIDIA runs the CUDA runtime image with the GPU attached.
	NVIDIA bool
	// RenderNodes runs the Vulkan runtime image with these DRM render
	// nodes (and nothing else from /dev) attached, for AMD or Intel GPUs.
	RenderNodes []string
	// Dashboards adds Prometheus and Grafana.
	Dashboards bool
	// Bootstrap is the first start of Open WebUI: its admin account is
	// created from env, and the edge is left out so nothing can reach the
	// sign-up page in that window.
	Bootstrap  bool
	AdminEmail string
	// Native leaves the model runtime out of Compose: it runs on the host
	// (macOS, for the GPU) and dials in to the edge over the link. The edge
	// then refuses to work while its container has a way out.
	Native bool
}

// Files is the generator's output, relative to Layout.Config.
type Files struct {
	Compose   []byte            // compose.json
	Runtime   []byte            // llama-swap.json (JSON is valid YAML)
	DNS       []byte            // dns.json
	Edge      []byte            // edge.json
	Extra     map[string][]byte // the dashboards' files by name
	DNSServer netip.Addr
}

func (p Params) validate() error {
	if p.Lock == nil || p.RuntimeImage == "" {
		return errors.New("lock and runtime image are required")
	}
	if !regexp.MustCompile(`^\d+:\d+$`).MatchString(p.User) {
		return fmt.Errorf("bad container user %q", p.User)
	}
	if !p.Subnet.Addr().Is4() || p.Subnet.Bits() != 24 || p.Subnet.Masked() != p.Subnet {
		return fmt.Errorf("core subnet must be an IPv4 /24, got %s", p.Subnet)
	}
	if p.Port < 1024 || p.Port > 65535 {
		return fmt.Errorf("port %d out of range", p.Port)
	}
	seen := map[string]bool{}
	for _, m := range p.Models {
		if !modelNameRE.MatchString(m.Name) || !modelFileRE.MatchString(m.File) || seen[m.Name] {
			return fmt.Errorf("bad or duplicate model %q (%s)", m.Name, m.File)
		}
		if m.Context < 256 || m.Context > 1<<20 || m.Threads < 0 || m.Threads > 1024 {
			return fmt.Errorf("model %s: bad context or threads", m.Name)
		}
		for _, f := range m.Flags {
			if !slices.Contains(modelFlags, f) && !modelFlagValueRE.MatchString(f) {
				return fmt.Errorf("model %s: bad flag %q", m.Name, f)
			}
		}
		seen[m.Name] = true
	}
	if p.Native && (p.NVIDIA || len(p.RenderNodes) > 0) {
		return errors.New("a native runtime has no GPU container")
	}
	if p.NVIDIA && len(p.RenderNodes) > 0 {
		return errors.New("the runtime drives NVIDIA GPUs or Vulkan ones, not both")
	}
	for _, n := range p.RenderNodes {
		if !renderNodeRE.MatchString(n) {
			return fmt.Errorf("bad render node %q", n)
		}
	}
	if p.Bootstrap && p.AdminEmail == "" {
		return errors.New("bootstrap needs an admin email")
	}
	return nil
}

// Generate renders the stack's config files.
func Generate(p Params) (*Files, error) {
	if err := p.validate(); err != nil {
		return nil, err
	}
	l := p.Layout
	sec := func(name string) string { return filepath.Join(l.Secrets, name) }
	dnsIP := p.Subnet.Addr().As4()
	dnsIP[3] = 53
	dnsAddr := netip.AddrFrom4(dnsIP)
	hosts := []string{edge.SubChat + "." + edge.DefaultDomain, edge.SubAPI + "." + edge.DefaultDomain, edge.SubAdmin + "." + edge.DefaultDomain}

	if p.Dashboards = p.Dashboards && !p.Bootstrap; p.Dashboards {
		hosts = append(hosts, edge.SubDash+"."+edge.DefaultDomain)
	}

	out := &Files{DNSServer: dnsAddr}
	var err error

	// hobkeep-dns: only the stack's own names resolve.
	allow := append([]string{ServiceDNS, ServiceEdge, ServiceRuntime, ServiceWebUI}, hosts...)
	if p.Dashboards {
		allow = append(allow, ServicePrometheus, ServiceGrafana)
	}
	sort.Strings(allow)
	if out.DNS, err = marshal(dnsguard.Config{Listen: ":53", Upstream: dnsguard.DefaultUpstream, Allow: allow, LogDir: "/var/log/hobkeep/egress"}); err != nil {
		return nil, err
	}

	// hobkeep-edge. The *_file fields are paths, not credentials.
	ec := edge.Config{ // #nosec G101 -- secret file paths, not secrets
		Listen:         ":" + strconv.Itoa(edge.DefaultPort),
		Domain:         edge.DefaultDomain,
		PublicPorts:    []int{p.Port, edge.DefaultPort},
		ChatUpstream:   fmt.Sprintf("http://%s:%d", ServiceWebUI, webuiPort),
		APIUpstream:    fmt.Sprintf("http://%s:%d", ServiceRuntime, runtimePort),
		AdminUpstream:  fmt.Sprintf("http://%s:%d", ServiceRuntime, runtimePort),
		KeysFile:       "/var/lib/hobkeep/edge/keys.json",
		PauseFile:      "/var/lib/hobkeep/edge/paused.json",
		MasterKeyFile:  "/run/secrets/upstream-api-key",
		AdminTokenFile: "/run/secrets/edge-admin-token",
	}
	if p.Native {
		ec.LinkTokenFile = "/run/secrets/" + secrets.EdgeLinkToken
		ec.RequireOffline = true
	}
	if p.Dashboards {
		ec.DashUpstream = fmt.Sprintf("http://%s:%d", ServiceGrafana, grafanaPort)
		ec.LoadFile = "/var/lib/hobkeep/edge/load.json"
		ec.MetricsTokenFile = "/run/secrets/" + secrets.EdgeMetricsToken
	}
	if out.Edge, err = marshal(ec); err != nil {
		return nil, err
	}

	// llama-swap: each llama-server binds loopback inside the runtime
	// container, so only llama-swap can reach it.
	models := map[string]any{}
	for _, m := range p.Models {
		cmd := fmt.Sprintf("/app/llama-server --host 127.0.0.1 --port ${PORT} --model /models/%s --ctx-size %d --no-webui", m.File, m.Context)
		if m.Threads > 0 {
			cmd += " --threads " + strconv.Itoa(m.Threads)
		}
		for _, f := range m.Flags {
			cmd += " " + f
		}
		models[m.Name] = map[string]any{"cmd": cmd, "ttl": 900}
	}
	if out.Runtime, err = marshal(map[string]any{
		"healthCheckTimeout": 300,
		"logLevel":           "info",
		"apiKeys":            []string{"${env.HOBKEEP_UPSTREAM_KEY}"},
		"helpagent":          map[string]any{"disable": true},
		"models":             models,
	}); err != nil {
		return nil, err
	}

	baseline := func(class string) map[string]any {
		return map[string]any{
			"user":         p.User,
			"read_only":    true,
			"cap_drop":     []string{"ALL"},
			"security_opt": []string{"no-new-privileges:true"},
			"tmpfs":        []string{"/tmp:rw,noexec,nosuid,nodev,size=256m"},
			"pids_limit":   512,
			"restart":      "unless-stopped",
			"init":         true,
			"labels":       map[string]string{LabelManaged: "true", LabelClass: class},
			"logging":      map[string]any{"driver": "json-file", "options": map[string]string{"max-size": "10m", "max-file": "3"}},
		}
	}
	coreNet := func(alias ...string) map[string]any {
		n := map[string]any{}
		if len(alias) > 0 {
			n["aliases"] = alias
		}
		return n
	}

	services := map[string]any{}

	dns := baseline("infra")
	dns["image"] = p.RuntimeImage
	dns["command"] = []string{"dns", "serve", "--config", "/etc/hobkeep/dns.json"}
	dns["sysctls"] = map[string]string{"net.ipv4.ip_unprivileged_port_start": "0"}
	dns["networks"] = map[string]any{NetCore: map[string]any{"ipv4_address": dnsAddr.String()}}
	dns["volumes"] = []string{
		filepath.Join(l.Config, "dns.json") + ":/etc/hobkeep/dns.json:ro",
		l.EgressLogs() + ":/var/log/hobkeep/egress:rw",
	}
	dns["mem_limit"] = "64m"
	services[ServiceDNS] = dns

	rt := baseline("runtime")
	rt["image"] = p.Lock.Images[ServiceRuntime].Ref
	rt["entrypoint"] = []string{"/app/llama-swap", "-config", "/etc/hobkeep/llama-swap.json", "-listen", ":" + strconv.Itoa(runtimePort)}
	rt["environment"] = map[string]string{"HOME": "/tmp"}
	rt["env_file"] = []string{sec("runtime.env")}
	rt["networks"] = map[string]any{NetCore: coreNet()}
	rt["dns"] = []string{dnsAddr.String()}
	rt["volumes"] = []string{
		filepath.Join(l.Config, "llama-swap.json") + ":/etc/hobkeep/llama-swap.json:ro",
		l.Models + ":/models:ro",
	}
	if p.NVIDIA {
		rt["image"] = p.Lock.Images[imageRuntimeCUDA].Ref
		rt["devices"] = []string{NVIDIADevice}
		// The image asks the legacy NVIDIA runtime hook for every GPU; CDI
		// already attached them, so the hook must do nothing.
		rt["environment"] = map[string]string{"HOME": "/tmp", "NVIDIA_VISIBLE_DEVICES": "void"}
	}
	if len(p.RenderNodes) > 0 {
		rt["image"] = p.Lock.Images[imageRuntimeVulkan].Ref
		var devs []string
		for _, n := range p.RenderNodes {
			// rw, not rwm: the container cannot create device nodes.
			devs = append(devs, n+":"+n+":rw")
		}
		rt["devices"] = devs
	}
	rt["healthcheck"] = map[string]any{"disable": true}
	rt["depends_on"] = []string{ServiceDNS}
	if !p.Native {
		services[ServiceRuntime] = rt
	}

	ui := baseline("data")
	ui["image"] = p.Lock.Images[ServiceWebUI].Ref
	ui["networks"] = map[string]any{NetCore: coreNet()}
	ui["dns"] = []string{dnsAddr.String()}
	ui["volumes"] = []string{filepath.Join(l.State, "open-webui") + ":/app/backend/data:rw"}
	ui["tmpfs"] = []string{"/tmp:rw,nosuid,nodev,size=512m"}
	ui["env_file"] = []string{sec("webui.env")}
	ui["environment"] = webUIEnv(p)
	ui["depends_on"] = []string{ServiceDNS}
	ui["mem_limit"] = "2g"
	services[ServiceWebUI] = ui

	if !p.Bootstrap {
		e := baseline("infra")
		e["image"] = p.RuntimeImage
		e["command"] = []string{"edge", "serve", "--config", "/etc/hobkeep/edge.json"}
		e["ports"] = []string{fmt.Sprintf("127.0.0.1:%d:%d", p.Port, edge.DefaultPort)}
		e["networks"] = map[string]any{NetCore: coreNet(hosts...), NetIngress: coreNet()}
		e["dns"] = []string{dnsAddr.String()}
		e["volumes"] = []string{
			filepath.Join(l.Config, "edge.json") + ":/etc/hobkeep/edge.json:ro",
			l.EdgeDir() + ":/var/lib/hobkeep/edge:ro",
			sec(secrets.UpstreamKey) + ":/run/secrets/upstream-api-key:ro",
			sec(secrets.EdgeAdminToken) + ":/run/secrets/edge-admin-token:ro",
		}
		if p.Native {
			e["volumes"] = append(e["volumes"].([]string), sec(secrets.EdgeLinkToken)+":/run/secrets/"+secrets.EdgeLinkToken+":ro")
		}
		if p.Dashboards {
			e["volumes"] = append(e["volumes"].([]string), sec(secrets.EdgeMetricsToken)+":/run/secrets/"+secrets.EdgeMetricsToken+":ro")
		}
		e["depends_on"] = []string{ServiceRuntime, ServiceWebUI}
		if p.Native {
			e["depends_on"] = []string{ServiceWebUI}
		}
		e["mem_limit"] = "128m"
		services[ServiceEdge] = e
	}

	if p.Dashboards {
		if out.Extra, err = dashboardFiles(); err != nil {
			return nil, err
		}
		addDashboards(p, services, baseline, coreNet, dnsAddr.String())
	}

	// A hash of each service's own config file in a label makes Compose
	// recreate the service when only the file's content changed.
	cfgHash := map[string][]byte{ServiceDNS: out.DNS, ServiceRuntime: out.Runtime, ServiceEdge: out.Edge}
	if p.Dashboards {
		cfgHash[ServicePrometheus] = slices.Concat(out.Extra["prometheus.json"], out.Extra["alerts.json"])
		cfgHash[ServiceGrafana] = slices.Concat(out.Extra["grafana-source.yaml"], out.Extra["grafana-provider.yaml"], out.Extra["grafana-dashboard.json"])
	}
	for name, svc := range services {
		sm := svc.(map[string]any)
		sm["container_name"] = name
		if b, ok := cfgHash[name]; ok {
			sum := sha256.Sum256(b)
			sm["labels"].(map[string]string)[LabelConfig] = hex.EncodeToString(sum[:8])
		}
	}
	compose := map[string]any{
		"name":     Project,
		"services": services,
		"networks": map[string]any{
			NetCore: map[string]any{
				"name":     NetCore,
				"internal": true,
				"ipam":     map[string]any{"config": []map[string]string{{"subnet": p.Subnet.String()}}},
				"labels":   map[string]string{LabelManaged: "true"},
			},
			NetIngress: map[string]any{
				"name":   NetIngress,
				"driver": "bridge",
				"driver_opts": map[string]string{
					"com.docker.network.bridge.enable_ip_masquerade": "false",
					"com.docker.network.bridge.host_binding_ipv4":    "127.0.0.1",
				},
				"labels": map[string]string{LabelManaged: "true"},
			},
		},
	}
	if out.Compose, err = marshal(compose); err != nil {
		return nil, err
	}
	return out, nil
}

// webUIEnv is Open WebUI's non-secret settings. Secrets (session key, its
// API key, the bootstrap password) come from webui.env.
func webUIEnv(p Params) map[string]string {
	env := map[string]string{
		"HOME":                            "/tmp",
		"WEBUI_URL":                       fmt.Sprintf("http://%s.%s:%d", edge.SubChat, edge.DefaultDomain, p.Port),
		"WEBUI_AUTH":                      "true",
		"ENABLE_SIGNUP":                   "false",
		"DEFAULT_USER_ROLE":               "pending",
		"ENABLE_OLLAMA_API":               "false",
		"ENABLE_OPENAI_API":               "true",
		"OPENAI_API_BASE_URL":             fmt.Sprintf("http://%s.%s:%d/v1", edge.SubAPI, edge.DefaultDomain, edge.DefaultPort),
		"OFFLINE_MODE":                    "true",
		"HF_HUB_OFFLINE":                  "1",
		"SCARF_NO_ANALYTICS":              "true",
		"DO_NOT_TRACK":                    "true",
		"ANONYMIZED_TELEMETRY":            "false",
		"ENABLE_VERSION_UPDATE_CHECK":     "false",
		"ENABLE_COMMUNITY_SHARING":        "false",
		"ENABLE_WEB_SEARCH":               "false",
		"ENABLE_CODE_EXECUTION":           "false",
		"ENABLE_CODE_INTERPRETER":         "false",
		"ENABLE_IMAGE_GENERATION":         "false",
		"RAG_EMBEDDING_MODEL_AUTO_UPDATE": "false",
		"RAG_RERANKING_MODEL_AUTO_UPDATE": "false",
		"WHISPER_MODEL_AUTO_UPDATE":       "false",
	}
	if p.Bootstrap {
		env["WEBUI_ADMIN_EMAIL"] = p.AdminEmail
		env["WEBUI_ADMIN_NAME"] = "admin"
	}
	return env
}

func marshal(v any) ([]byte, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

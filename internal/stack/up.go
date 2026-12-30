package stack

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/hobkeep/hobkeep/internal/apikey"
	"github.com/hobkeep/hobkeep/internal/edge"
	"github.com/hobkeep/hobkeep/internal/hardware"
	"github.com/hobkeep/hobkeep/internal/home"
	"github.com/hobkeep/hobkeep/internal/install"
	"github.com/hobkeep/hobkeep/internal/manifest"
	"github.com/hobkeep/hobkeep/internal/models"
	"github.com/hobkeep/hobkeep/internal/secrets"
)

// Docker runs docker commands. *dockercli.Client implements it.
type Docker interface {
	Run(ctx context.Context, timeout time.Duration, args ...string) ([]byte, error)
}

// DefaultSubnet is hobkeep_core's default address range.
var DefaultSubnet = netip.MustParsePrefix("10.213.0.0/24")

// Options for Up.
type Options struct {
	Root       string // hobkeep directory
	Port       int
	Subnet     netip.Prefix
	AdminEmail string
	// Dashboards turns Prometheus and Grafana on or off; nil keeps the
	// last choice (off at first).
	Dashboards *bool
	Docker     Docker
	// Executable is the linux hobkeep binary baked into the runtime image
	// (normally os.Executable(); on macOS, the Linux build for the Docker
	// Desktop VM).
	Executable string
	// StartNative starts the model runtime on the host (macOS), once the
	// stack is up and config/native.json is written. Required on macOS.
	StartNative func(context.Context) error
	// LinuxExecutable, when Executable is empty, provides the Linux binary
	// (macOS: a release downloads the one its pin names). It may record
	// what it writes in m.
	LinuxExecutable func(context.Context, home.Layout, *manifest.Manifest) (string, error)
	Out             io.Writer
	// Hardware detects the machine; nil means the real one.
	Hardware func(context.Context) hardware.Report
	// HealthTimeout bounds each wait for a service; zero means 5 minutes.
	HealthTimeout time.Duration
}

// UpResult reports what Up did.
type UpResult struct {
	Bootstrapped  bool   `json:"bootstrapped"`
	AdminEmail    string `json:"admin_email,omitempty"`
	AdminPassword string `json:"admin_password,omitempty"` // set only on the first start; shown once
	ChatURL       string `json:"chat_url"`
	APIURL        string `json:"api_url"`
	// DashURL is set while the dashboards are on, DashPassword (the first
	// one; it can be changed in Grafana) when they were asked for now.
	DashURL      string   `json:"dash_url,omitempty"`
	DashPassword string   `json:"dash_password,omitempty"`
	Models       []string `json:"models"`
	// GPU is the GPU models run on; empty means the CPU.
	GPU string `json:"gpu,omitempty"`
}

// Up prepares the hobkeep directory, secrets, keys and config, and starts
// the stack. It is idempotent: running it again regenerates config and lets
// Compose converge.
func Up(ctx context.Context, o Options) (*UpResult, error) {
	native := runtime.GOOS == "darwin"
	switch {
	case runtime.GOOS == "linux":
	case native && runtime.GOARCH == "arm64":
		if o.StartNative == nil {
			return nil, errors.New("no way to start the native model runtime")
		}
	default:
		return nil, errors.New("hobkeep up runs on Linux, on Windows inside the hobkeep WSL distro, and on Apple Silicon Macs")
	}
	if p, err := Paused(o.Root); err != nil {
		return nil, err
	} else if p != nil {
		return nil, fmt.Errorf("%w: run hobkeep game off first", ErrPaused)
	}
	if o.Port == 0 {
		o.Port = DefaultPort()
	}
	if !o.Subnet.IsValid() {
		o.Subnet = DefaultSubnet
	}
	if o.AdminEmail == "" {
		o.AdminEmail = "admin@hobkeep.localhost"
	}
	if o.HealthTimeout == 0 {
		o.HealthTimeout = 5 * time.Minute
	}
	out := o.Out
	if out == nil {
		out = io.Discard
	}
	lock, err := LoadLock()
	if err != nil {
		return nil, err
	}
	d := o.Docker
	if _, err := d.Run(ctx, time.Minute, "compose", "version", "--short"); err != nil {
		return nil, fmt.Errorf("docker compose plugin not available: %w", err)
	}
	// On a Mac, Docker Desktop is the only Docker, and the edge's way out
	// is closed by IsolateEdge instead.
	if !native {
		if err := refuseDockerDesktop(ctx, d); err != nil {
			return nil, err
		}
	}
	user, rootless, err := containerUser(ctx, d)
	if err != nil {
		return nil, err
	}
	if !rootless {
		fmt.Fprintln(out, "warning: Docker is running rootful; hobkeep's default is rootless Docker. Containers still run as your user with no capabilities.")
	}

	l, m, err := install.PrepareHome(o.Root)
	if err != nil {
		return nil, err
	}
	defer m.Close()
	for _, dir := range []string{l.EdgeDir(), l.EgressLogs(), filepath.Join(l.State, "open-webui")} {
		if err := ensureDir(m, dir); err != nil {
			return nil, err
		}
	}

	st, err := secrets.Open(l)
	if err != nil {
		return nil, err
	}
	if _, err := st.Ensure(m, secrets.Stack...); err != nil {
		return nil, err
	}
	if native {
		if _, err := st.Ensure(m, secrets.EdgeLinkToken); err != nil {
			return nil, err
		}
	}
	set, err := loadSettings(l)
	if err != nil {
		return nil, err
	}
	if o.Dashboards != nil && *o.Dashboards != set.Dashboards {
		set.Dashboards = *o.Dashboards
		if err := set.save(l); err != nil {
			return nil, err
		}
	}
	if set.Dashboards {
		for _, dir := range []string{prometheusDir(l), grafanaDir(l)} {
			if err := ensureDir(m, dir); err != nil {
				return nil, err
			}
		}
		if _, err := st.Ensure(m, secrets.Dashboards...); err != nil {
			return nil, err
		}
	}
	webuiKey, err := ensureWebUIKey(m, l, st)
	if err != nil {
		return nil, err
	}
	upstream, err := st.Read(secrets.UpstreamKey)
	if err != nil {
		return nil, err
	}
	if err := writeSecretFile(m, filepath.Join(l.Secrets, "runtime.env"), "HOBKEEP_UPSTREAM_KEY="+upstream+"\n"); err != nil {
		return nil, err
	}

	exe := o.Executable
	if exe == "" && o.LinuxExecutable != nil {
		if exe, err = o.LinuxExecutable(ctx, l, m); err != nil {
			return nil, err
		}
	}
	if exe == "" {
		return nil, errors.New("no hobkeep binary for the containers")
	}
	image, err := buildRuntimeImage(ctx, d, m, exe)
	if err != nil {
		return nil, err
	}
	found, err := ScanModels(l.Models)
	if err != nil {
		return nil, err
	}
	models, err := checkModels(out, o.Root, l.Models, found)
	if err != nil {
		return nil, err
	}

	detect := o.Hardware
	if detect == nil {
		detect = func(ctx context.Context) hardware.Report { return hardware.Detect(ctx, hardware.DefaultSources()) }
	}
	hw := detect(ctx)
	gpu := ""
	var pick gpuPick
	if native {
		// llama.cpp puts every layer it can on the Mac's GPU by itself.
		gpu = "Apple GPU (Metal)"
		for _, g := range hw.GPUs {
			gpu = g.Model + " (Metal)"
		}
	} else {
		pick = pickGPU(ctx, d, out, hw, image, user)
		gpu = pick.Name
		models, err = tune(out, o.Root, hw, pick.Vendor, models)
		if err != nil {
			return nil, err
		}
	}

	res := &UpResult{
		GPU:        gpu,
		AdminEmail: o.AdminEmail,
		ChatURL:    fmt.Sprintf("http://%s.%s:%d", edge.SubChat, edge.DefaultDomain, o.Port),
		APIURL:     fmt.Sprintf("http://%s.%s:%d/v1", edge.SubAPI, edge.DefaultDomain, o.Port),
	}
	if set.Dashboards {
		res.DashURL = fmt.Sprintf("http://%s.%s:%d", edge.SubDash, edge.DefaultDomain, o.Port)
		if o.Dashboards != nil {
			if res.DashPassword, err = st.Read(secrets.GrafanaAdminPass); err != nil {
				return nil, err
			}
		}
	}
	for _, mo := range models {
		res.Models = append(res.Models, mo.Name)
	}
	p := Params{Layout: l, Lock: lock, RuntimeImage: image, User: user, Subnet: o.Subnet, Port: o.Port, Models: models, NVIDIA: pick.Vendor == hardware.VendorNVIDIA, RenderNodes: pick.RenderNodes, Native: native, Dashboards: set.Dashboards, AdminEmail: o.AdminEmail}

	secretKey, err := st.Read(secrets.WebUISecretKey)
	if err != nil {
		return nil, err
	}
	webuiEnv := "WEBUI_SECRET_KEY=" + secretKey + "\nOPENAI_API_KEY=" + webuiKey + "\n"

	// First start: create the Open WebUI admin from env with no published
	// port, then restart without the password in the environment.
	if _, err := os.Stat(filepath.Join(l.State, "open-webui", "webui.db")); errors.Is(err, fs.ErrNotExist) {
		pass, err := st.Read(secrets.WebUIAdminPass)
		if err != nil {
			return nil, err
		}
		p.Bootstrap = true
		if err := writeSecretFile(m, filepath.Join(l.Secrets, "webui.env"), webuiEnv+"WEBUI_ADMIN_PASSWORD="+pass+"\n"); err != nil {
			return nil, err
		}
		fmt.Fprintln(out, "Creating the Open WebUI admin account (no port is published yet)...")
		if err := apply(ctx, d, m, l, p); err != nil {
			return nil, err
		}
		if err := waitWebUI(ctx, d, o.HealthTimeout); err != nil {
			return nil, err
		}
		res.Bootstrapped, res.AdminPassword = true, pass
		p.Bootstrap = false
	}
	if err := writeSecretFile(m, filepath.Join(l.Secrets, "webui.env"), webuiEnv); err != nil {
		return nil, err
	}
	fmt.Fprintln(out, "Starting the stack...")
	if err := apply(ctx, d, m, l, p); err != nil {
		return nil, err
	}
	if native {
		if err := IsolateEdge(ctx, d, image); err != nil {
			return nil, err
		}
		nc, err := json.MarshalIndent(NativeConfig{EdgePort: o.Port, RuntimePort: o.Port + 1, Models: models, Image: image}, "", "  ")
		if err != nil {
			return nil, err
		}
		path := filepath.Join(l.Config, NativeFile)
		if !m.Has(manifest.KindFile, path) {
			if err := m.Record(manifest.KindFile, path, map[string]string{manifest.AttrClass: manifest.ClassData}, func() error { return nil }); err != nil {
				return nil, err
			}
		}
		if err := os.WriteFile(path, append(nc, '\n'), 0o600); err != nil {
			return nil, err
		}
		if !m.Has(manifest.KindService, NativeAgentLabel) {
			if err := m.Record(manifest.KindService, NativeAgentLabel, map[string]string{"type": "launchd"}, func() error { return nil }); err != nil {
				return nil, err
			}
		}
		fmt.Fprintln(out, "Starting the model runtime on the Mac's GPU...")
		if err := o.StartNative(ctx); err != nil {
			return nil, err
		}
	}
	if err := waitWebUI(ctx, d, o.HealthTimeout); err != nil {
		return nil, err
	}
	return res, nil
}

// containerUser picks the user containers run as; see Params.User.
func containerUser(ctx context.Context, d Docker) (string, bool, error) {
	b, err := d.Run(ctx, time.Minute, "info", "--format", "{{json .SecurityOptions}}")
	if err != nil {
		return "", false, err
	}
	var opts []string
	_ = json.Unmarshal(bytes.TrimSpace(b), &opts)
	for _, s := range opts {
		if strings.Contains(s, "rootless") {
			return "0:0", true, nil
		}
	}
	uid, gid := os.Getuid(), os.Getgid()
	if uid == 0 {
		return "", false, errors.New("refusing to run the stack as root with rootful Docker; run hobkeep as your own user")
	}
	return fmt.Sprintf("%d:%d", uid, gid), false, nil
}

// refuseDockerDesktop stops hobkeep on Docker Desktop, whose virtual machine
// gives every network that is not internal a way to the internet, whatever
// enable_ip_masquerade says. That would include hobkeep-edge's.
func refuseDockerDesktop(ctx context.Context, d Docker) error {
	b, err := d.Run(ctx, time.Minute, "info", "--format", "{{json .OperatingSystem}}")
	if err != nil {
		return err
	}
	if strings.Contains(string(b), "Docker Desktop") {
		return errors.New("Docker Desktop cannot keep hobkeep's containers offline; install Docker Engine (https://docs.docker.com/engine/install/) and run hobkeep with that. If both are installed, docker context use default switches to it")
	}
	return nil
}

func ensureDir(m *manifest.Manifest, dir string) error {
	if m.Has(manifest.KindDir, dir) {
		return home.CheckPrivate(dir)
	}
	return m.Record(manifest.KindDir, dir, map[string]string{manifest.AttrClass: manifest.ClassData}, func() error {
		if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
		return home.CheckPrivate(dir)
	})
}

// writeSecretFile replaces a secret-bearing file atomically with mode 0600.
func writeSecretFile(m *manifest.Manifest, path, content string) error {
	write := func() error {
		tmp := path + ".tmp"
		_ = os.Remove(tmp)
		f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // #nosec G304 -- fixed names inside the secrets dir
		if err != nil {
			return err
		}
		if _, err := f.WriteString(content); err != nil {
			_ = f.Close()
			return err
		}
		if err := f.Sync(); err != nil {
			_ = f.Close()
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
		return os.Rename(tmp, path)
	}
	if m.Has(manifest.KindSecret, path) {
		return write()
	}
	return m.Record(manifest.KindSecret, path, nil, write)
}

// ensureWebUIKey creates Open WebUI's per-app key on first run.
func ensureWebUIKey(m *manifest.Manifest, l home.Layout, st *secrets.Store) (string, error) {
	return ensureAppKey(m, l, st, secrets.WebUIAPIKey, apikey.CreateOptions{Label: "open-webui", RatePerMin: 600})
}

const chatKeyLabel = "hobkeep-chat"

// ReadChatKey returns the chat page's per-app key, or "" if there is none
// that works.
func ReadChatKey(root string) string {
	l := home.At(root)
	st, err := secrets.Open(l)
	if err != nil {
		return ""
	}
	v, err := st.Read(secrets.ChatAPIKey)
	if err != nil {
		return ""
	}
	tok, err := apikey.Parse(v)
	if err != nil {
		return ""
	}
	recs, err := apikey.NewStore(l.EdgeKeys()).List()
	if err != nil {
		return ""
	}
	for _, r := range recs {
		if r.ID == tok.ID && r.Active(time.Now()) {
			return v
		}
	}
	return ""
}

// CreateChatKey replaces the chat page's per-app key. It may only chat and
// list models. The caller keeps up and down from running meanwhile.
func CreateChatKey(root string) (string, error) {
	l := home.At(root)
	st, err := secrets.Open(l)
	if err != nil {
		return "", err
	}
	m, err := manifest.Open(l.Manifest)
	if err != nil {
		return "", err
	}
	defer m.Close()
	return replaceAppKey(m, l, st, secrets.ChatAPIKey, apikey.CreateOptions{Label: chatKeyLabel, Routes: []apikey.Route{apikey.RouteChat, apikey.RouteModels}})
}

// ensureAppKey returns the per-app key in the secret file name, and creates
// it on first use.
func ensureAppKey(m *manifest.Manifest, l home.Layout, st *secrets.Store, name string, o apikey.CreateOptions) (string, error) {
	if v, err := st.Read(name); err == nil {
		if _, perr := apikey.Parse(v); perr == nil {
			return v, nil
		}
	}
	return replaceAppKey(m, l, st, name, o)
}

func replaceAppKey(m *manifest.Manifest, l home.Layout, st *secrets.Store, name string, o apikey.CreateOptions) (string, error) {
	store := apikey.NewStore(l.EdgeKeys())
	if recs, err := store.List(); err == nil {
		for _, r := range recs {
			if r.Label == o.Label && r.Active(time.Now()) {
				if _, err := store.Revoke(r.ID); err != nil {
					return "", err
				}
			}
		}
	}
	tok, _, err := store.Create(o)
	if err != nil {
		return "", err
	}
	path, err := st.Path(name)
	if err != nil {
		return "", err
	}
	if err := writeSecretFile(m, path, tok.String()+"\n"); err != nil {
		return "", err
	}
	return tok.String(), nil
}

// buildRuntimeImage packages the hobkeep binary as the image hobkeep-edge
// and hobkeep-dns run. The tag is the binary's hash, so an unchanged
// binary is not rebuilt.
func buildRuntimeImage(ctx context.Context, d Docker, m *manifest.Manifest, exe string) (string, error) {
	b, err := os.ReadFile(exe) // #nosec G304 -- our own executable
	if err != nil {
		return "", fmt.Errorf("reading the hobkeep binary: %w", err)
	}
	sum := sha256.Sum256(b)
	tag := "hobkeep-runtime:" + hex.EncodeToString(sum[:6])
	if _, err := d.Run(ctx, time.Minute, "image", "inspect", "--format", "{{.Id}}", "--", tag); err == nil {
		return tag, nil
	}
	dir, err := os.MkdirTemp("", "hobkeep-image-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	if err := os.WriteFile(filepath.Join(dir, "hobkeep"), b, 0o755); err != nil { // #nosec G306 G703 -- fixed name in a private temp dir
		return "", err
	}
	// The service runs with umask 0077, which would leave the binary
	// unreadable to the unprivileged user the image runs it as.
	if err := os.Chmod(filepath.Join(dir, "hobkeep"), 0o755); err != nil { // #nosec G302 -- an executable in a private temp dir
		return "", err
	}
	df := "FROM scratch\nCOPY hobkeep /hobkeep\nUSER 65532:65532\nENTRYPOINT [\"/hobkeep\"]\n"
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(df), 0o600); err != nil {
		return "", err
	}
	err = m.Record(manifest.KindImage, tag, nil, func() error {
		_, err := d.Run(ctx, 5*time.Minute, "build", "--quiet", "--label", LabelManaged+"=true", "--tag", tag, dir)
		return err
	})
	return tag, err
}

// apply writes the generated files and runs docker compose up.
func apply(ctx context.Context, d Docker, m *manifest.Manifest, l home.Layout, p Params) error {
	files, err := Generate(p)
	if err != nil {
		return err
	}
	write := map[string][]byte{"compose.json": files.Compose, "llama-swap.json": files.Runtime, "dns.json": files.DNS, "edge.json": files.Edge}
	maps.Copy(write, files.Extra)
	for name, b := range write {
		path := filepath.Join(l.Config, name)
		if !m.Has(manifest.KindFile, path) {
			if err := m.Record(manifest.KindFile, path, map[string]string{manifest.AttrClass: manifest.ClassData}, func() error { return nil }); err != nil {
				return err
			}
		}
		if err := os.WriteFile(path, b, 0o600); err != nil { // #nosec G306 -- read by containers running as the same user
			return err
		}
	}
	// Record what Compose will create before it creates it, so an
	// interrupted start is still fully reversible.
	type object struct {
		kind manifest.Kind
		id   string
	}
	var seqs []int
	objs := []object{
		{manifest.KindNetwork, NetCore}, {manifest.KindNetwork, NetIngress},
		{manifest.KindContainer, ServiceDNS}, {manifest.KindContainer, ServiceRuntime},
		{manifest.KindContainer, ServiceWebUI}, {manifest.KindContainer, ServiceEdge},
	}
	if p.Dashboards && !p.Bootstrap {
		objs = append(objs, object{manifest.KindContainer, ServicePrometheus}, object{manifest.KindContainer, ServiceGrafana})
	}
	for _, obj := range objs {
		if obj.id == ServiceEdge && p.Bootstrap {
			continue
		}
		if m.Has(obj.kind, obj.id) {
			continue
		}
		seq, err := m.Begin(obj.kind, obj.id, nil)
		if err != nil {
			return err
		}
		seqs = append(seqs, seq)
	}
	args := []string{"compose", "--project-name", Project, "--file", filepath.Join(l.Config, "compose.json"), "up", "--detach", "--remove-orphans", "--pull", "missing"}
	if _, err := d.Run(ctx, pullTimeout, args...); err != nil {
		return err
	}
	for _, s := range seqs {
		if err := m.Done(s); err != nil {
			return err
		}
	}
	return nil
}

// pullTimeout bounds a start that has to pull the images first: about
// 5 GB with the CUDA runtime.
const pullTimeout = 60 * time.Minute

// waitWebUI waits for Open WebUI to answer its health endpoint from inside
// its own container (nothing is published during bootstrap).
func waitWebUI(ctx context.Context, d Docker, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		_, err := d.Run(ctx, 30*time.Second, "exec", ServiceWebUI, "curl", "-sf", "-o", "/dev/null", fmt.Sprintf("http://127.0.0.1:%d/health", webuiPort))
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("open-webui did not become healthy within %v: %w", timeout, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

// ScanModels lists *.gguf files in dir as models named after the file.
func ScanModels(dir string) ([]Model, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []Model
	for _, e := range ents {
		if !e.Type().IsRegular() || !modelFileRE.MatchString(e.Name()) {
			continue
		}
		name := strings.TrimSuffix(e.Name(), ".gguf")
		if !modelNameRE.MatchString(name) {
			continue
		}
		out = append(out, Model{Name: name, File: e.Name(), Context: 4096})
	}
	slices.SortFunc(out, func(a, b Model) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// Down stops and removes the stack's containers and networks. Config,
// secrets, data and models stay.
func Down(ctx context.Context, d Docker, root string) error {
	l := home.At(root)
	compose := filepath.Join(l.Config, "compose.json")
	if _, err := os.Stat(compose); err != nil {
		return fmt.Errorf("no stack config at %s; nothing to stop", compose)
	}
	_, err := d.Run(ctx, 5*time.Minute, "compose", "--project-name", Project, "--file", compose, "down")
	return err
}

// ServiceStatus is one row of `hobkeep status`.
type ServiceStatus struct {
	Service string `json:"service"`
	State   string `json:"state"`
	Health  string `json:"health,omitempty"`
	Image   string `json:"image"`
	Ports   string `json:"ports,omitempty"`
}

// Status lists the stack's containers.
func Status(ctx context.Context, d Docker) ([]ServiceStatus, error) {
	b, err := d.Run(ctx, time.Minute, "ps", "--all", "--filter", "label="+LabelManaged+"=true", "--format", "{{json .}}")
	if err != nil {
		return nil, err
	}
	var out []ServiceStatus
	for _, line := range bytes.Split(bytes.TrimSpace(b), []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		var row struct {
			Names, State, Status, Image, Ports string
		}
		if err := json.Unmarshal(line, &row); err != nil {
			return nil, err
		}
		s := ServiceStatus{Service: row.Names, State: row.State, Image: row.Image, Ports: row.Ports}
		if i := strings.Index(row.Status, "("); i >= 0 {
			s.Health = strings.Trim(row.Status[i:], "()")
		}
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b ServiceStatus) int { return strings.Compare(a.Service, b.Service) })
	return out, nil
}

// checkModels keeps the models that pass models.CheckFile. A file that
// fails is left out of the runtime config, with the reason; a file put in
// the folder by hand still needs a valid GGUF structure.
func checkModels(out io.Writer, root, dir string, found []Model) ([]Model, error) {
	in, err := models.LoadInstalled(root)
	if err != nil {
		return nil, err
	}
	var ok []Model
	for _, m := range found {
		err := in.CheckFile(dir, m.File)
		switch {
		case err == nil:
			ok = append(ok, m)
		case errors.Is(err, models.ErrNotFromCatalog):
			fmt.Fprintf(out, "note: %s was not installed from the catalog; its structure is valid, but its source and chat template are not verified\n", m.File)
			ok = append(ok, m)
		default:
			fmt.Fprintf(out, "refusing to load %s: %v\n", m.File, err)
		}
	}
	return ok, nil
}

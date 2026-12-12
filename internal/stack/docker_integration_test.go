package stack

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A 19 MB llama.cpp test model, pinned to a repository commit and checked
// against its SHA-256 before use.
const (
	testModelURL  = "https://huggingface.co/ggml-org/models/resolve/499bc8821c6b12b4e53c5bffcb21ec206f212d81/tinyllamas/stories15M-q4_0.gguf"
	testModelSHA  = "66967fbece6dbe97886593fdbb73589584927e29119ec31f08090732d1861739"
	testModelName = "stories15M-q4_0"

	// The smallest useful model in the embedded catalog (2.7 GB).
	realModelID   = "qwen3.5-4b-q4_k_m"
	realModelName = "Qwen3.5-4B-Q4_K_M"
)

// TestRealDockerStack is the v0.1 vertical slice: hobkeep up with a tiny
// CPU model, a chat completion through hobkeep-edge with a per-app key,
// the container baseline checked on the running containers, then down and
// uninstall leaving nothing behind. Runs only with HOBKEEP_DOCKER_TESTS=1.
func TestRealDockerStack(t *testing.T) {
	if os.Getenv("HOBKEEP_DOCKER_TESTS") != "1" {
		t.Skip("set HOBKEEP_DOCKER_TESTS=1 to run against a real Docker daemon")
	}
	work := t.TempDir()
	bin := filepath.Join(work, "hobkeep")
	build := exec.Command("go", "build", "-trimpath", "-o", bin, "../../cmd/hobkeep") // #nosec G204 -- test helper
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	hk := filepath.Join(work, "home")
	port := freePort(t)
	var b [1]byte
	_, _ = rand.Read(b[:])
	subnet := fmt.Sprintf("10.214.%d.0/24", int(b[0])%200+20)

	run := func(args ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, args...) // #nosec G204 -- test helper
		cmd.Env = append(os.Environ(), "HOBKEEP_HOME="+hk)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("hobkeep %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	docker := func(args ...string) (string, error) {
		out, err := exec.Command("docker", args...).CombinedOutput() // #nosec G204 -- test helper
		return string(out), err
	}
	t.Cleanup(func() {
		if t.Failed() {
			for _, c := range []string{ServiceDNS, ServiceRuntime, ServiceWebUI, ServiceEdge} {
				out, _ := docker("logs", "--tail", "60", c)
				t.Logf("--- %s logs:\n%s", c, out)
			}
		}
		cmd := exec.Command(bin, "uninstall", "--yes", "--report", filepath.Join(work, "report.txt")) // #nosec G204 -- test helper
		cmd.Env = append(os.Environ(), "HOBKEEP_HOME="+hk)
		_ = cmd.Run()
	})

	// First up: no models yet. Bootstraps the Open WebUI admin.
	out := run("up", "--port", fmt.Sprint(port), "--subnet", subnet)
	if !strings.Contains(out, "Password:") {
		t.Fatalf("first up did not print the admin password once:\n%s", out)
	}
	pass := strings.TrimSpace(out[strings.LastIndex(out, "Password:")+len("Password:"):])
	if env, _ := os.ReadFile(filepath.Join(hk, "secrets", "webui.env")); strings.Contains(string(env), pass) {
		t.Fatal("admin password left in Open WebUI's environment after bootstrap")
	}
	if insp, _ := docker("inspect", "--format", "{{json .Config.Env}}", ServiceWebUI); strings.Contains(insp, pass) {
		t.Fatal("admin password visible in docker inspect")
	}

	// Add the model and converge.
	fetchModel(t, filepath.Join(hk, "models", testModelName+".gguf"))
	out = run("up", "--port", fmt.Sprint(port), "--subnet", subnet)
	if strings.Contains(out, "Password:") {
		t.Fatal("admin password printed again")
	}
	// The key is the first line on stdout; the notes after it go to stderr,
	// which run combines.
	key, _, _ := strings.Cut(run("keys", "create", "--label", "ci", "--models", testModelName), "\n")
	key = strings.TrimSpace(key)
	if !strings.HasPrefix(key, "hobkeep_") {
		t.Fatalf("keys create printed no key first: %q", key)
	}

	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	call := func(method, host, path, auth, body string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(method, base+path, strings.NewReader(body))
		req.Host = host
		if auth != "" {
			req.Header.Set("Authorization", "Bearer "+auth)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := (&http.Client{Timeout: 5 * time.Minute}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		rb, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return resp.StatusCode, string(rb)
	}
	api := fmt.Sprintf("api.hobkeep.localhost:%d", port)
	chatBody := `{"model":"` + testModelName + `","messages":[{"role":"user","content":"Once upon a time"}],"max_tokens":16}`

	// The edge needs up to a second to see the new key.
	time.Sleep(time.Second)
	code, body := call("POST", api, "/v1/chat/completions", key, chatBody)
	if code != 200 || !strings.Contains(body, `"choices"`) {
		t.Fatalf("chat completion through the edge: %d %s", code, body)
	}
	if code, _ := call("POST", api, "/v1/chat/completions", "", chatBody); code != 401 {
		t.Errorf("no key: %d", code)
	}
	if code, _ := call("GET", "evil.example", "/", "", ""); code != 421 {
		t.Errorf("foreign Host: %d", code)
	}
	if code, _ := call("GET", fmt.Sprintf("chat.hobkeep.localhost:%d", port), "/", "", ""); code != 200 {
		t.Errorf("Open WebUI through the edge: %d", code)
	}
	if code, _ := call("GET", fmt.Sprintf("admin.hobkeep.localhost:%d", port), "/running", "", ""); code != 401 {
		t.Errorf("admin without token: %d", code)
	}

	// Baseline on the running containers.
	for _, c := range []string{ServiceDNS, ServiceRuntime, ServiceWebUI, ServiceEdge} {
		insp, err := docker("inspect", "--format",
			`{{json .HostConfig.CapDrop}} {{.HostConfig.ReadonlyRootfs}} {{.HostConfig.Privileged}} {{json .HostConfig.SecurityOpt}} {{.Config.User}} {{json .HostConfig.PortBindings}}`, c)
		if err != nil {
			t.Fatalf("inspect %s: %v %s", c, err, insp)
		}
		if !strings.Contains(insp, `["ALL"]`) || !strings.Contains(insp, " true false ") || !strings.Contains(insp, "no-new-privileges:true") {
			t.Errorf("%s baseline: %s", c, insp)
		}
		if c != ServiceEdge && !strings.HasSuffix(strings.TrimSpace(insp), "{}") {
			t.Errorf("%s publishes ports: %s", c, insp)
		}
		if c == ServiceEdge && !strings.Contains(insp, `"HostIp":"127.0.0.1"`) {
			t.Errorf("edge not bound to loopback: %s", insp)
		}
	}

	// No container on the core network can reach out.
	if out, err := docker("exec", ServiceWebUI, "curl", "-sS", "-m", "5", "-o", "/dev/null", "https://example.com/"); err == nil {
		t.Errorf("open-webui reached the internet: %s", out)
	}

	// hobkeep doctor on the running stack: the baseline, loopback ports,
	// telemetry, isolated networks, and the live egress probe must pass.
	var rep struct {
		Results []struct{ ID, Status, Detail string }
	}
	if err := json.Unmarshal([]byte(run("doctor", "--json")), &rep); err != nil {
		t.Fatalf("doctor: %v", err)
	}
	got := map[string]string{}
	for _, r := range rep.Results {
		got[r.ID] = r.Status
		t.Logf("doctor %s: %s %s", r.ID, r.Status, r.Detail)
	}
	for _, id := range []string{"containers", "ports", "telemetry", "networks", "egress", "home", "secrets"} {
		if got[id] != "pass" {
			t.Errorf("doctor %s: %s", id, got[id])
		}
	}
	if logs, _ := os.ReadDir(filepath.Join(hk, "logs", "egress")); len(logs) == 0 {
		t.Error("the probe's denied lookup left no egress log")
	}

	var rows []ServiceStatus
	if err := json.Unmarshal([]byte(run("status", "--json")), &rows); err != nil || len(rows) != 4 {
		t.Fatalf("status: %v %+v", err, rows)
	}
	for _, r := range rows {
		if r.State != "running" {
			t.Errorf("%s is %s", r.Service, r.State)
		}
	}

	// A real catalog model, pulled and verified the way a user would, gives
	// a sensible answer on the CPU.
	t.Log(run("models", "pull", realModelID))
	run("up", "--port", fmt.Sprint(port), "--subnet", subnet)
	key, _, _ = strings.Cut(run("keys", "create", "--label", "ci-real", "--models", realModelName), "\n")
	time.Sleep(time.Second)
	start := time.Now()
	code, body = call("POST", api, "/v1/chat/completions", strings.TrimSpace(key),
		`{"model":"`+realModelName+`","messages":[{"role":"user","content":"What is the capital of France? Answer with one word."}],"max_tokens":32,"temperature":0,"chat_template_kwargs":{"enable_thinking":false}}`)
	if code != 200 || !strings.Contains(body, "Paris") {
		t.Errorf("real model: %d %s", code, body)
	}
	t.Logf("real model answered in %s: %s", time.Since(start).Round(time.Second), body)

	run("down")
	if out, _ := docker("ps", "-q", "--filter", "label="+LabelManaged+"=true"); strings.TrimSpace(out) != "" {
		t.Errorf("containers left after down: %s", out)
	}
	run("uninstall", "--yes", "--report", filepath.Join(work, "report.txt"))
	if _, err := os.Stat(hk); !os.IsNotExist(err) {
		t.Errorf("hobkeep directory left after uninstall: %v", err)
	}
	for _, kind := range []string{"network", "volume"} {
		if out, _ := docker(kind, "ls", "-q", "--filter", "label="+LabelManaged+"=true"); strings.TrimSpace(out) != "" {
			t.Errorf("%ss left after uninstall: %s", kind, out)
		}
	}
}

func freePort(t *testing.T) int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func fetchModel(t *testing.T, dst string) {
	t.Helper()
	resp, err := http.Get(testModelURL) // #nosec G107 -- pinned test URL
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("model download: %s", resp.Status)
	}
	tmp := dst + ".part"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // #nosec G304 -- test path
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, 64<<20)); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	if got := hex.EncodeToString(h.Sum(nil)); got != testModelSHA {
		t.Fatalf("model checksum %s, want %s", got, testModelSHA)
	}
	if err := os.Rename(tmp, dst); err != nil {
		t.Fatal(err)
	}
}

package stack

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestRealDockerGPUPlumbing runs the stack with a stand-in NVIDIA GPU: a
// fake nvidia-smi and a CDI spec whose device is /dev/null, both set up by
// testdata/fake-gpu.sh. It proves everything around the GPU on a real
// daemon: detection, the CUDA image, the CDI device on a read-only
// container with no capabilities, and that only the runtime gets it. It
// cannot prove that CUDA computes; that needs a real card. Runs only with
// HOBKEEP_FAKE_GPU=1.
func TestRealDockerGPUPlumbing(t *testing.T) {
	if os.Getenv("HOBKEEP_FAKE_GPU") != "1" {
		t.Skip("set HOBKEEP_FAKE_GPU=1 after running testdata/fake-gpu.sh")
	}
	work := t.TempDir()
	bin := filepath.Join(work, "hobkeep")
	build := exec.Command("go", "build", "-trimpath", "-o", bin, "../../cmd/hobkeep") // #nosec G204 -- test helper
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	hk := filepath.Join(work, "home")
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(bin, args...) // #nosec G204 -- test helper
		cmd.Env = append(os.Environ(), "HOBKEEP_HOME="+hk)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("hobkeep %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	docker := func(args ...string) string {
		out, _ := exec.Command("docker", args...).CombinedOutput() // #nosec G204 -- test helper
		return strings.TrimSpace(string(out))
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("runtime logs:\n%s", docker("logs", "--tail", "80", ServiceRuntime))
		}
		cmd := exec.Command(bin, "uninstall", "--yes", "--report", filepath.Join(work, "report.txt")) // #nosec G204 -- test helper
		cmd.Env = append(os.Environ(), "HOBKEEP_HOME="+hk)
		_ = cmd.Run()
	})
	port := freePort(t)
	var b [1]byte
	_, _ = rand.Read(b[:])
	up := []string{"up", "--port", fmt.Sprint(port), "--subnet", fmt.Sprintf("10.215.%d.0/24", int(b[0])%200+20)}
	run(up...)
	fetchModel(t, filepath.Join(hk, "models", testModelName+".gguf"))
	out := run(up...)
	if !strings.Contains(out, "Runs on: NVIDIA GeForce RTX 5060 Ti") {
		t.Fatalf("up did not pick the GPU:\n%s", out)
	}

	lock, err := LoadLock()
	if err != nil {
		t.Fatal(err)
	}
	if img := docker("inspect", "--format", "{{.Config.Image}}", ServiceRuntime); img != lock.Images[imageRuntimeCUDA].Ref {
		t.Errorf("runtime image %s", img)
	}
	if out := docker("exec", ServiceRuntime, "ls", "-l", "/dev/nvidia0"); !strings.HasPrefix(out, "crw") {
		t.Errorf("no GPU device in the runtime: %s", out)
	}
	for _, c := range []string{ServiceDNS, ServiceWebUI, ServiceEdge} {
		if reqs := docker("inspect", "--format", "{{json .HostConfig.DeviceRequests}}", c); reqs != "null" && reqs != "[]" {
			t.Errorf("%s has devices: %s", c, reqs)
		}
	}

	// With no real GPU behind the device llama.cpp falls back to the CPU,
	// so a completion shows the CUDA image runs under the baseline.
	key, _, _ := strings.Cut(run("keys", "create", "--label", "ci"), "\n")
	time.Sleep(time.Second)
	req, _ := http.NewRequest("POST", fmt.Sprintf("http://127.0.0.1:%d/v1/chat/completions", port),
		strings.NewReader(`{"model":"`+testModelName+`","messages":[{"role":"user","content":"Once"}],"max_tokens":8}`))
	req.Host = fmt.Sprintf("api.hobkeep.localhost:%d", port)
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(key))
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 5 * time.Minute}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20)); resp.StatusCode != 200 {
		t.Errorf("completion: %d %s", resp.StatusCode, body)
	}

	var rep struct {
		Results []struct{ ID, Status, Detail string }
	}
	if err := json.Unmarshal([]byte(run("doctor", "--json")), &rep); err != nil {
		t.Fatal(err)
	}
	for _, r := range rep.Results {
		if r.ID == "containers" && r.Status != "pass" {
			t.Errorf("doctor containers: %s %s", r.Status, r.Detail)
		}
	}
}

// TestRealDockerAMDPlumbing runs the stack with a stand-in AMD GPU (see
// testdata/fake-amd.sh): detection from sysfs, the check that the
// runtime's user can open the render node, the Vulkan image with only that
// node attached, and doctor accepting it. It cannot prove that Vulkan
// computes; that needs a real card. Runs only with HOBKEEP_FAKE_AMD=1.
func TestRealDockerAMDPlumbing(t *testing.T) {
	if os.Getenv("HOBKEEP_FAKE_AMD") != "1" {
		t.Skip("set HOBKEEP_FAKE_AMD=1 after running testdata/fake-amd.sh")
	}
	const node = "/dev/dri/renderD128"
	work := t.TempDir()
	bin := filepath.Join(work, "hobkeep")
	build := exec.Command("go", "build", "-trimpath", "-o", bin, "../../cmd/hobkeep") // #nosec G204 -- test helper
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	hk := filepath.Join(work, "home")
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(bin, args...) // #nosec G204 -- test helper
		cmd.Env = append(os.Environ(), "HOBKEEP_HOME="+hk)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("hobkeep %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	docker := func(args ...string) string {
		out, _ := exec.Command("docker", args...).CombinedOutput() // #nosec G204 -- test helper
		return strings.TrimSpace(string(out))
	}
	acl := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("sudo", append([]string{"setfacl"}, args...)...).CombinedOutput(); err != nil { // #nosec G204 -- test helper
			t.Fatalf("setfacl %v: %v\n%s", args, err, out)
		}
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("runtime logs:\n%s", docker("logs", "--tail", "80", ServiceRuntime))
		}
		cmd := exec.Command(bin, "uninstall", "--yes", "--report", filepath.Join(work, "report.txt")) // #nosec G204 -- test helper
		cmd.Env = append(os.Environ(), "HOBKEEP_HOME="+hk)
		_ = cmd.Run()
	})
	port := freePort(t)
	var b [1]byte
	_, _ = rand.Read(b[:])
	up := []string{"up", "--port", fmt.Sprint(port), "--subnet", fmt.Sprintf("10.216.%d.0/24", int(b[0])%200+20)}
	run(up...)
	fetchModel(t, filepath.Join(hk, "models", testModelName+".gguf"))

	// Only root may open the node: up says so and uses the CPU.
	out := run(up...)
	if !strings.Contains(out, "cannot open "+node) || !strings.Contains(out, "Runs on: the CPU") {
		t.Fatalf("up without access:\n%s", out)
	}
	// What the udev rule does: an ACL entry for the user containers run as.
	acl("-m", fmt.Sprintf("u:%d:rw", os.Getuid()), node)
	out = run(up...)
	if !strings.Contains(out, "Runs on: AMD GPU (device 0x744c) (Vulkan, experimental)") {
		t.Fatalf("up did not pick the GPU:\n%s", out)
	}

	lock, err := LoadLock()
	if err != nil {
		t.Fatal(err)
	}
	if img := docker("inspect", "--format", "{{.Config.Image}}", ServiceRuntime); img != lock.Images[imageRuntimeVulkan].Ref {
		t.Errorf("runtime image %s", img)
	}
	want := `[{"PathOnHost":"` + node + `","PathInContainer":"` + node + `","CgroupPermissions":"rw"}]`
	if devs := docker("inspect", "--format", "{{json .HostConfig.Devices}}", ServiceRuntime); devs != want {
		t.Errorf("runtime devices %s", devs)
	}
	for _, c := range []string{ServiceDNS, ServiceWebUI, ServiceEdge} {
		if devs := docker("inspect", "--format", "{{json .HostConfig.Devices}}", c); devs != "null" && devs != "[]" {
			t.Errorf("%s has devices: %s", c, devs)
		}
	}

	// With no real GPU behind the node llama.cpp falls back to the CPU,
	// so a completion shows the Vulkan image runs under the baseline.
	key, _, _ := strings.Cut(run("keys", "create", "--label", "ci"), "\n")
	time.Sleep(time.Second)
	req, _ := http.NewRequest("POST", fmt.Sprintf("http://127.0.0.1:%d/v1/chat/completions", port),
		strings.NewReader(`{"model":"`+testModelName+`","messages":[{"role":"user","content":"Once"}],"max_tokens":8}`))
	req.Host = fmt.Sprintf("api.hobkeep.localhost:%d", port)
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(key))
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 5 * time.Minute}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20)); resp.StatusCode != 200 {
		t.Errorf("completion: %d %s", resp.StatusCode, body)
	}

	var rep struct {
		Results []struct{ ID, Status, Detail string }
	}
	if err := json.Unmarshal([]byte(run("doctor", "--json")), &rep); err != nil {
		t.Fatal(err)
	}
	for _, r := range rep.Results {
		if r.ID == "containers" && r.Status != "pass" {
			t.Errorf("doctor containers: %s %s", r.Status, r.Detail)
		}
	}
	acl("-x", fmt.Sprintf("u:%d", os.Getuid()), node)
}

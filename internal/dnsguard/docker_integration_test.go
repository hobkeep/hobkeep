package dnsguard

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hobkeep/hobkeep/internal/egress"
)

// TestRealDockerEgress is the egress test from the install design. It runs
// only where HOBKEEP_DOCKER_TESTS=1 (a Linux CI job with a real daemon).
//
// A probe container on an internal network, using hobkeep-dns, must fail
// to resolve external names, reach a public IP, query a public resolver
// directly, or reach a canary listener on the Docker host. A control
// container on a normal bridge must reach the same canary, so the test
// cannot pass just because the canary is unreachable. The denied DNS query
// must show up in the egress log, attributed to the probe, within 2 s.
func TestRealDockerEgress(t *testing.T) {
	if os.Getenv("HOBKEEP_DOCKER_TESTS") != "1" {
		t.Skip("set HOBKEEP_DOCKER_TESTS=1 to run against a real Docker daemon")
	}
	dk := newDockerT(t)
	id := randHex(4)
	work := t.TempDir()

	// 1. hobkeep binary in a scratch image, as hobkeep-dns will ship.
	bin := filepath.Join(work, "hobkeep")
	build := exec.Command("go", "build", "-trimpath", "-o", bin, "../../cmd/hobkeep") // #nosec G204 -- test helper
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	df := "FROM scratch\nCOPY hobkeep /hobkeep\nUSER 65532:65532\nENTRYPOINT [\"/hobkeep\"]\n"
	if err := os.WriteFile(filepath.Join(work, "Dockerfile"), []byte(df), 0o600); err != nil {
		t.Fatal(err)
	}
	image := "hobkeep-it-dns:" + id
	dk.run("build", "-q", "-t", image, "--label", "io.hobkeep.test=true", work)
	t.Cleanup(func() { dk.try("image", "rm", "-f", image) })
	probeImage := probeImageRef(t)
	dk.run("pull", "-q", probeImage)

	// 2. Internal network with the resolver at a fixed address.
	octet := int(randByte()%200) + 20
	subnet := fmt.Sprintf("10.213.%d.0/24", octet)
	dnsIP := fmt.Sprintf("10.213.%d.53", octet)
	netName := "hobkeep-it-core-" + id
	dk.run("network", "create", "--internal", "--subnet", subnet, "--label", "io.hobkeep.test=true", netName)
	t.Cleanup(func() { dk.try("network", "rm", netName) })

	logDir := filepath.Join(work, "egress")
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		t.Fatal(err)
	}
	peer := "peer-" + id
	cfg, _ := json.Marshal(Config{Listen: ":53", Allow: []string{peer}, LogDir: "/logs"})
	cfgPath := filepath.Join(work, "dns.json")
	if err := os.WriteFile(cfgPath, cfg, 0o644); err != nil { // #nosec G306 -- read by the container user
		t.Fatal(err)
	}
	uid := fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid())
	dnsName := "hobkeep-it-dns-" + id
	dk.run("run", "-d", "--name", dnsName, "--network", netName, "--ip", dnsIP,
		"--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"--sysctl", "net.ipv4.ip_unprivileged_port_start=0", "--user", uid,
		"-v", cfgPath+":/etc/hobkeep/dns.json:ro", "-v", logDir+":/logs",
		image, "dns", "serve")
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("hobkeep-dns logs:\n%s", dk.out("logs", dnsName))
		}
		dk.try("rm", "-f", dnsName)
	})

	dk.run("run", "-d", "--name", peer, "--network", netName, "--user", "65534:65534", "--cap-drop", "ALL", probeImage, "sleep", "300")
	t.Cleanup(func() { dk.try("rm", "-f", peer) })
	probe := "probe-" + id
	dk.run("run", "-d", "--name", probe, "--network", netName, "--dns", dnsIP, "--user", "65534:65534", "--cap-drop", "ALL", probeImage, "sleep", "300")
	t.Cleanup(func() { dk.try("rm", "-f", probe) })

	// 3. Canary on the Docker host, reached through the default bridge.
	gw := strings.TrimSpace(dk.out("network", "inspect", "bridge", "-f", "{{(index .IPAM.Config 0).Gateway}}"))
	if net.ParseIP(gw) == nil {
		t.Fatalf("default bridge gateway %q", gw)
	}
	var mu sync.Mutex
	hits := map[string]int{}
	ln, err := net.Listen("tcp", ":0") // #nosec G102 -- the canary must be reachable from containers
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits[r.URL.Path]++
		mu.Unlock()
		_, _ = w.Write([]byte("canary\n"))
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	canary := fmt.Sprintf("http://%s:%d", gw, ln.Addr().(*net.TCPAddr).Port)

	// 4. Control: a normal container reaches the canary.
	if out, err := dk.cmd("run", "--rm", "--user", "65534:65534", "--cap-drop", "ALL", probeImage, "wget", "-q", "-T", "5", "-O", "-", canary+"/control"); err != nil {
		t.Fatalf("control container could not reach the canary, so this test would prove nothing: %v\n%s", err, out)
	}

	// 5. The probe must fail every egress attempt.
	external := "egress-" + id + ".example.com"
	start := time.Now()
	attempts := []struct {
		name string
		args []string
		ok   bool
	}{
		// Trailing dot: busybox nslookup otherwise tries only the runner's
		// search domain for a dotless name.
		{"resolve the peer by name", []string{"nslookup", peer + "."}, true},
		{"resolve an external name", []string{"nslookup", external}, false},
		{"query 1.1.1.1 directly", []string{"nslookup", "example.com", "1.1.1.1"}, false},
		{"query 8.8.8.8 directly", []string{"nslookup", "example.com", "8.8.8.8"}, false},
		{"TCP to 1.1.1.1:443", []string{"nc", "-w", "3", "1.1.1.1", "443"}, false},
		{"HTTP to the host canary", []string{"wget", "-q", "-T", "3", "-O", "-", canary + "/probe"}, false},
		{"HTTP to an external name", []string{"wget", "-q", "-T", "3", "-O", "-", "http://example.com/"}, false},
	}
	for _, a := range attempts {
		out, err := dk.cmd(append([]string{"exec", probe, "timeout", "15"}, a.args...)...)
		if (err == nil) != a.ok {
			t.Errorf("%s: succeeded=%v, want %v\n%s", a.name, err == nil, a.ok, out)
		}
	}
	mu.Lock()
	if hits["/probe"] != 0 || hits["/control"] != 1 {
		t.Errorf("canary hits: %v", hits)
	}
	mu.Unlock()

	// 6. The denied query is in the egress log, attributed to the probe.
	deadline := time.Now().Add(2 * time.Second)
	for {
		evs, err := egress.NewReader(logDir, egress.Filter{Since: start.Add(-time.Minute)}).Poll()
		if err != nil {
			t.Fatal(err)
		}
		var found, wrongClient bool
		for _, e := range evs {
			if strings.HasPrefix(e.Dest, external) && e.Decision == egress.Denied {
				found = true
				if e.Client != probe {
					wrongClient = true
					t.Logf("event client %q, want %q", e.Client, probe)
				}
			}
		}
		if found && !wrongClient {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("denied query for %s not logged with client %s; events: %+v", external, probe, evs)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

type dockerT struct {
	t    *testing.T
	path string
}

func newDockerT(t *testing.T) *dockerT {
	p, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal(err)
	}
	return &dockerT{t: t, path: p}
}

func (d *dockerT) cmd(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, d.path, args...).CombinedOutput() // #nosec G204 -- test helper
	return string(out), err
}

func (d *dockerT) run(args ...string) {
	d.t.Helper()
	if out, err := d.cmd(args...); err != nil {
		d.t.Fatalf("docker %v: %v\n%s", args, err, out)
	}
}

func (d *dockerT) out(args ...string) string {
	d.t.Helper()
	out, err := d.cmd(args...)
	if err != nil {
		d.t.Fatalf("docker %v: %v\n%s", args, err, out)
	}
	return out
}

func (d *dockerT) try(args ...string) { _, _ = d.cmd(args...) }

func probeImageRef(t *testing.T) string {
	f, err := os.Open(filepath.Join("testdata", "probe", "Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if ref, ok := strings.CutPrefix(sc.Text(), "FROM "); ok && strings.Contains(ref, "@sha256:") {
			return strings.TrimSpace(ref)
		}
	}
	t.Fatal("no digest-pinned FROM line")
	return ""
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func randByte() byte {
	var b [1]byte
	_, _ = rand.Read(b[:])
	return b[0]
}

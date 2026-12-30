//go:build darwin

package native

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hobkeep/hobkeep/internal/download"
	"github.com/hobkeep/hobkeep/internal/egress"
)

// The test binary doubles as the probe the sandbox self-test runs.
func TestMain(m *testing.M) {
	if len(os.Args) == 4 && os.Args[1] == "probe" {
		_ = json.NewEncoder(os.Stdout).Encode(Probe(os.Args[2], os.Args[3]))
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func testProfile(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	cache, err := UserCacheDir(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	p, err := Profile(Paths{Programs: []string{filepath.Join(d, "programs")}, Models: filepath.Join(d, "models"), Config: filepath.Join(d, "c.yaml"), Cache: cache, Temp: filepath.Join(d, "tmp")})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// The real sandbox, on macOS: it holds, and the self-test notices when it
// does not.
func TestSelfTest(t *testing.T) {
	if _, err := os.Stat(SandboxExec); err != nil {
		t.Skip("no sandbox-exec")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	secrets := t.TempDir()
	if err := SelfTest(context.Background(), testProfile(t), exe, secrets, "probe"); err != nil {
		t.Fatal(err)
	}
	// hobkeep's own binary, as the engine will run it.
	if bin := os.Getenv("HOBKEEP_TEST_BINARY"); bin != "" {
		if err := SelfTest(context.Background(), testProfile(t), bin, secrets, "native", "probe"); err != nil {
			t.Fatalf("hobkeep native probe: %v", err)
		}
	}
	// A profile that lets everything through fails.
	if err := SelfTest(context.Background(), "(version 1)\n(allow default)\n", exe, secrets, "probe"); err == nil || !strings.Contains(err.Error(), "secret was reachable") {
		t.Fatalf("open profile: %v", err)
	}
}

// TestRealRuntime downloads the pinned programs and a 19 MB test model,
// then runs it on the GPU through llama-swap in the sandbox. Set
// HOBKEEP_TEST_NATIVE=1; it needs the internet.
func TestRealRuntime(t *testing.T) {
	if os.Getenv("HOBKEEP_TEST_NATIVE") != "1" {
		t.Skip("set HOBKEEP_TEST_NATIVE=1")
	}
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "Application Support", "hobkeep") // a space, as on a real Mac
	log, err := egress.OpenLog(filepath.Join(dir, "logs"), egress.SourceDownloader)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	pins, err := Pins()
	if err != nil {
		t.Fatal(err)
	}
	progs, err := Install(ctx, filepath.Join(dir, "runtime"), pins, download.Options{Log: log})
	if err != nil {
		t.Fatal(err)
	}
	models := filepath.Join(dir, "models")
	if err := os.MkdirAll(models, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := download.Fetch(ctx, download.File{
		Name:   "stories15M-q4_0.gguf",
		URL:    "https://huggingface.co/ggml-org/models/resolve/499bc8821c6b12b4e53c5bffcb21ec206f212d81/tinyllamas/stories15M-q4_0.gguf",
		SHA256: "66967fbece6dbe97886593fdbb73589584927e29119ec31f08090732d1861739", Size: 19077344,
	}, models, download.Options{Log: log, Allow: []string{"huggingface.co", "*.hf.co"}}); err != nil {
		t.Fatal(err)
	}
	server := filepath.Join(progs["llama.cpp"], "llama-b12464", "llama-server")
	cfg, err := Config(server, models, []Model{{Name: "test", File: "stories15M-q4_0.gguf", Context: 128, Flags: []string{"-ngl", "99"}}})
	if err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "runtime.yaml")
	if err := os.WriteFile(cfgPath, cfg, 0o600); err != nil {
		t.Fatal(err)
	}
	cache, err := UserCacheDir(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(dir, "tmp")
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		t.Fatal(err)
	}
	prof, err := Profile(Paths{Programs: []string{progs["llama-swap"], progs["llama.cpp"]}, Models: models, Config: cfgPath, Cache: cache, Temp: tmp})
	if err != nil {
		t.Fatal(err)
	}
	exe, _ := os.Executable()
	if err := SelfTest(ctx, prof, exe, dir, "probe"); err != nil {
		t.Fatal(err)
	}
	profPath := filepath.Join(dir, "runtime.sb")
	if err := os.WriteFile(profPath, []byte(prof), 0o600); err != nil {
		t.Fatal(err)
	}
	logf, _ := os.Create(filepath.Join(dir, "runtime.log"))
	defer logf.Close()
	const key = "upstream-key-uuuuuuuuuuuuuuuuuuuuuuuuuuuuuu"
	p, err := Runtime{Swap: filepath.Join(progs["llama-swap"], "llama-swap"), Profile: profPath, Config: cfgPath, Port: 17096, Key: key, Temp: tmp, Log: logf}.Start(ctx)
	if err != nil {
		b, _ := os.ReadFile(logf.Name())
		t.Fatalf("%v\n%s", err, b)
	}
	defer p.Stop()
	ask := func(k string) (int, string) {
		req, _ := http.NewRequest(http.MethodPost, "http://127.0.0.1:17096/v1/chat/completions", strings.NewReader(`{"model":"test","max_tokens":20,"messages":[{"role":"user","content":"Once upon a time"}]}`))
		req.Header.Set("Authorization", "Bearer "+k)
		req.Header.Set("Content-Type", "application/json")
		resp, err := (&http.Client{Timeout: time.Minute}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, _ := ask("wrong"); code != http.StatusUnauthorized {
		t.Errorf("wrong key: %d", code)
	}
	if code, body := ask(key); code != 200 || !strings.Contains(body, `"content"`) {
		t.Fatalf("%d %s", code, body)
	}
	p.Stop()
	b, _ := os.ReadFile(logf.Name())
	if !strings.Contains(string(b), "Health check passed") {
		t.Errorf("log: %s", b)
	}
	fmt.Println("runtime log tail:", string(b[max(0, len(b)-300):]))
}

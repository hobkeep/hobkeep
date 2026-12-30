//go:build darwin

package native

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hobkeep/hobkeep/internal/apikey"
	"github.com/hobkeep/hobkeep/internal/download"
	"github.com/hobkeep/hobkeep/internal/edge"
	"github.com/hobkeep/hobkeep/internal/egress"
)

// TestRealChain: a client with a hobkeep key asks hobkeep-edge, the edge has
// no route to the runtime and uses the link, the supervisor's link reaches
// llama-swap in the sandbox, and the model answers from the GPU. Set
// HOBKEEP_TEST_NATIVE=1.
func TestRealChain(t *testing.T) {
	if os.Getenv("HOBKEEP_TEST_NATIVE") != "1" {
		t.Skip("set HOBKEEP_TEST_NATIVE=1")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dir := filepath.Join(t.TempDir(), "Application Support", "hobkeep")
	log, err := egress.OpenLog(filepath.Join(dir, "logs"), egress.SourceDownloader)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	pins, _ := Pins()
	progs, err := Install(ctx, filepath.Join(dir, "runtime"), pins, download.Options{Log: log})
	if err != nil {
		t.Fatal(err)
	}
	models := filepath.Join(dir, "models")
	_ = os.MkdirAll(models, 0o700)
	if _, err := download.Fetch(ctx, download.File{Name: "stories15M-q4_0.gguf",
		URL:    "https://huggingface.co/ggml-org/models/resolve/499bc8821c6b12b4e53c5bffcb21ec206f212d81/tinyllamas/stories15M-q4_0.gguf",
		SHA256: "66967fbece6dbe97886593fdbb73589584927e29119ec31f08090732d1861739", Size: 19077344,
	}, models, download.Options{Log: log, Allow: []string{"huggingface.co", "*.hf.co"}}); err != nil {
		t.Fatal(err)
	}

	secrets := filepath.Join(dir, "secrets")
	_ = os.MkdirAll(secrets, 0o700)
	write := func(name, v string) string {
		p := filepath.Join(secrets, name)
		if err := os.WriteFile(p, []byte(v+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	const master = "upstream-key-uuuuuuuuuuuuuuuuuuuuuuuuuuuuuu"
	const linkTok = "link-token-llllllllllllllllllllllllllllllll"
	keys := filepath.Join(dir, "keys.json")
	tok, _, err := apikey.NewStore(keys).Create(apikey.CreateOptions{Label: "chain"})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	cfg := &edge.Config{PublicPorts: []int{port}, APIUpstream: "http://runtime.invalid", AdminUpstream: "http://runtime.invalid",
		KeysFile: keys, MasterKeyFile: write("master", master), AdminTokenFile: write("admin", strings.Repeat("a", 40)), LinkTokenFile: write("link", linkTok)}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	srv, err := edge.New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ctx, ln) }()

	exe, _ := os.Executable()
	sup := &Supervisor{Programs: progs, ModelDir: models, State: filepath.Join(dir, "state"), Port: 17094, Key: master,
		Models: []Model{{Name: "test", File: "stories15M-q4_0.gguf", Context: 128, Flags: []string{"-ngl", "99"}}},
		Probe:  exe, ProbeArgs: []string{"probe"}, Secrets: secrets,
		Edge: ln.Addr().String(), EdgeHost: "admin.hobkeep.localhost:" + itoa(port), LinkToken: linkTok,
		Log: slog.New(slog.NewTextHandler(os.Stderr, nil))}
	_ = os.MkdirAll(sup.State, 0o700)
	done := make(chan error, 1)
	go func() { done <- sup.Run(ctx) }()

	deadline := time.Now().Add(time.Minute)
	for {
		req, _ := http.NewRequest(http.MethodPost, "http://"+ln.Addr().String()+"/v1/chat/completions",
			strings.NewReader(`{"model":"test","max_tokens":12,"messages":[{"role":"user","content":"Once upon a time"}]}`))
		req.Host = "api.hobkeep.localhost:" + itoa(port)
		req.Header.Set("Authorization", "Bearer "+tok.String())
		req.Header.Set("Content-Type", "application/json")
		resp, err := (&http.Client{Timeout: time.Minute}).Do(req)
		if err == nil {
			b, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == 200 && strings.Contains(string(b), `"content"`) {
				t.Logf("answer: %.120s", b)
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%d %s", resp.StatusCode, b)
			}
		} else if time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(300 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(20 * time.Second):
		t.Error("the supervisor did not stop")
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

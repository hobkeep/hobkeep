package engine

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/hobkeep/hobkeep/internal/api"
	"github.com/hobkeep/hobkeep/internal/buildinfo"
	"github.com/hobkeep/hobkeep/internal/client"
	"github.com/hobkeep/hobkeep/internal/hardware"
)

var testInfo = buildinfo.Info{Version: "v0.0.0-test", GoVersion: "go-test", Platform: "test/test"}

func TestHandlerVersion(t *testing.T) {
	rec := httptest.NewRecorder()
	New(testInfo).Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, api.PathVersion, nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q", ct)
	}
	var got api.VersionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.APIVersion != api.Version || got.Engine != testInfo {
		t.Fatalf("unexpected response %+v", got)
	}
}

func TestHandlerRejectsUnknownAndWrongMethod(t *testing.T) {
	h := New(testInfo).Handler()
	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{http.MethodPost, api.PathVersion, http.StatusMethodNotAllowed},
		{http.MethodGet, "/v1/nope", http.StatusNotFound},
		{http.MethodGet, "/", http.StatusNotFound},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		if rec.Code != tc.want {
			t.Errorf("%s %s = %d, want %d", tc.method, tc.path, rec.Code, tc.want)
		}
	}
}

// shortTempDir returns a private temp dir with a path short enough for
// sun_path limits (104 bytes on macOS).
func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "hk")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func TestEngineOverUnixSocket(t *testing.T) {
	sock := filepath.Join(shortTempDir(t), "run", "engine.sock")
	ln, err := Listen(sock)
	if err != nil {
		t.Fatal(err)
	}

	if runtime.GOOS != "windows" {
		fi, err := os.Stat(sock)
		if err != nil {
			t.Fatal(err)
		}
		if perm := fi.Mode().Perm(); perm != 0o600 {
			t.Errorf("socket perm = %o, want 600", perm)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- New(testInfo).Serve(ctx, ln) }()

	c := client.New(sock)
	reqCtx, reqCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer reqCancel()

	v, err := c.Version(reqCtx)
	if err != nil {
		t.Fatal(err)
	}
	if v.Engine.Version != testInfo.Version {
		t.Errorf("engine version = %q", v.Engine.Version)
	}
	h, err := c.Health(reqCtx)
	if err != nil || h.Status != "ok" {
		t.Fatalf("health = %+v, %v", h, err)
	}

	// A second engine must refuse to take over a live socket.
	if _, err := Listen(sock); !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("second Listen err = %v, want ErrAlreadyRunning", err)
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Serve returned %v", err)
	}
}

func TestListenRefusesNonSocket(t *testing.T) {
	path := filepath.Join(shortTempDir(t), "engine.sock")
	if err := os.WriteFile(path, []byte("not a socket"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Listen(path); err == nil {
		t.Fatal("Listen replaced a regular file")
	}
	if b, _ := os.ReadFile(path); string(b) != "not a socket" {
		t.Fatal("regular file was modified")
	}
}

func TestListenRefusesInsecureDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permissions only")
	}
	dir := filepath.Join(shortTempDir(t), "open")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil { //nolint:gosec // deliberately insecure for the test
		t.Fatal(err)
	}
	if _, err := Listen(filepath.Join(dir, "engine.sock")); err == nil {
		t.Fatal("Listen accepted a group/world-readable directory")
	}
}

func TestHandlerHardware(t *testing.T) {
	src, err := hardware.FixtureSources(filepath.Join("..", "hardware", "testdata", "machines", "wsl2-ryzen9600x-rtx5060ti"))
	if err != nil {
		t.Fatal(err)
	}
	s := New(testInfo)
	s.hardware = src
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, api.PathHardware, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	var r hardware.Report
	if err := json.Unmarshal(rec.Body.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	if r.Schema != hardware.SchemaVersion || len(r.GPUs) != 1 || r.GPUs[0].Model != "NVIDIA GeForce RTX 5060 Ti" {
		t.Fatalf("unexpected report %+v", r)
	}
}

func TestPeerPolicy(t *testing.T) {
	self := os.Getuid()
	private := peerPolicy(-1)
	if !private(self) || !private(0) {
		t.Fatal("own user and root must be allowed")
	}
	if private(self + 12345) {
		t.Fatal("another user allowed on a private socket")
	}
	// A uid that does not exist is never a group member.
	if peerPolicy(4242)(2147480000) {
		t.Fatal("unknown uid allowed")
	}
}

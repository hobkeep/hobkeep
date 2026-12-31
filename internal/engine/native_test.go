package engine

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/hobkeep/hobkeep/internal/home"
	"github.com/hobkeep/hobkeep/internal/stack"
)

func writeFile(t *testing.T, path string, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// The status lists the native runtime, and says so when its service runs
// but the runtime itself does not answer.
func TestStatusNativeRuntime(t *testing.T) {
	s, c, root := stackServer(t)
	l := home.At(root)
	state := "running"
	s.stack.agent = func(context.Context) string { return state }

	if rows, err := c.StackStatus(t.Context()); err != nil || len(rows) != 0 {
		t.Fatalf("without a native runtime: %v %v", rows, err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	addr := srv.Listener.Addr()
	use := func(a net.Addr) {
		addr = a
		writeFile(t, filepath.Join(l.Config, stack.NativeFile), stack.NativeConfig{RuntimePort: a.(*net.TCPAddr).Port})
	}
	use(addr)

	check := func(what, wantState, wantHealth string) {
		t.Helper()
		rows, err := c.StackStatus(t.Context())
		if err != nil || len(rows) != 1 {
			t.Fatalf("%s: %v %v", what, rows, err)
		}
		if r := rows[0]; r.Service != NativeService || r.State != wantState || r.Health != wantHealth || r.Ports != addr.String() {
			t.Errorf("%s: %+v", what, r)
		}
	}
	check("answers", "running", "healthy")
	srv.Close()
	check("nothing listens", "running", "unhealthy")

	// Frozen: the system accepts the connection, and no answer comes.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	use(ln.Addr())
	check("frozen", "running", "unhealthy")
	writeFile(t, l.EdgePause(), stack.Pause{Reason: "test"})
	check("game mode", "running", "")
	state = ""
	check("not loaded", "stopped", "")
}

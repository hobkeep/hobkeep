package engine

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hobkeep/hobkeep/internal/api"
	"github.com/hobkeep/hobkeep/internal/apikey"
	"github.com/hobkeep/hobkeep/internal/bundle"
	"github.com/hobkeep/hobkeep/internal/catalog"
	"github.com/hobkeep/hobkeep/internal/client"
	"github.com/hobkeep/hobkeep/internal/doctor"
	"github.com/hobkeep/hobkeep/internal/egress"
	"github.com/hobkeep/hobkeep/internal/home"
	"github.com/hobkeep/hobkeep/internal/models"
	"github.com/hobkeep/hobkeep/internal/stack"
)

type fakeDocker struct{}

func (fakeDocker) Run(context.Context, time.Duration, ...string) ([]byte, error) { return nil, nil }

// stackServer runs an engine with fake stack dependencies on a temp socket.
func stackServer(t *testing.T) (*Server, *client.Client, string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "home")
	if err := os.MkdirAll(filepath.Join(root, "state", "edge"), 0o700); err != nil {
		t.Fatal(err)
	}
	s := New(testInfo)
	s.stack = &stackDeps{
		home:       func() (string, error) { return root, nil },
		docker:     func(context.Context) (stack.Docker, error) { return fakeDocker{}, nil },
		executable: func() (string, error) { return "/bin/hobkeep", nil },
		up: func(_ context.Context, o stack.Options) (*stack.UpResult, error) {
			fmt.Fprintf(o.Out, "Preparing %s\nStarting on port %d", o.Root, o.Port)
			return &stack.UpResult{ChatURL: "http://chat", APIURL: "http://api", Models: []string{"m"}}, nil
		},
		down:    func(context.Context, stack.Docker, string) error { return nil },
		status:  func(context.Context, stack.Docker) ([]stack.ServiceStatus, error) { return nil, nil },
		catalog: func(string) (*catalog.Catalog, error) { return catalog.Load() },
		check: func(context.Context, string) (bundle.Status, error) {
			return bundle.Status{}, bundle.ErrNotConfigured
		},
		pull: func(_ context.Context, r string, _ *catalog.Catalog, id string, o models.PullOptions) (*models.Result, error) {
			if r != root {
				return nil, fmt.Errorf("root %s", r)
			}
			o.Progress(id + " 50%")
			return &models.Result{Model: id, Files: []string{"f.gguf"}}, nil
		},
	}
	sock := filepath.Join(shortTempDir(t), "engine.sock")
	ln, err := Listen(sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx, ln) }()
	t.Cleanup(func() { cancel(); <-done })
	return s, client.New(sock), root
}

func TestStackEndpoints(t *testing.T) {
	_, c, root := stackServer(t)
	ctx := context.Background()

	var lines []string
	res, err := c.StackUp(ctx, api.StackUpRequest{Port: 7100, Subnet: "10.213.0.0/24"}, func(l string) { lines = append(lines, l) })
	if err != nil {
		t.Fatal(err)
	}
	if res.ChatURL != "http://chat" || len(lines) != 2 || lines[0] != "Preparing "+root || lines[1] != "Starting on port 7100" {
		t.Fatalf("res %+v lines %q", res, lines)
	}
	rows, err := c.StackStatus(ctx)
	if err != nil || rows == nil || len(rows) != 0 {
		t.Fatalf("status %v %v", rows, err)
	}
	if err := c.StackDown(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestStackUpError(t *testing.T) {
	s, c, _ := stackServer(t)
	s.stack.up = func(_ context.Context, o stack.Options) (*stack.UpResult, error) {
		fmt.Fprintln(o.Out, "Pulling")
		return nil, errors.New("compose failed")
	}
	if _, err := c.StackUp(context.Background(), api.StackUpRequest{}, nil); err == nil || !strings.Contains(err.Error(), "compose failed") {
		t.Fatalf("err = %v", err)
	}
}

func TestStackBusy(t *testing.T) {
	s, c, _ := stackServer(t)
	release := make(chan struct{})
	started := make(chan struct{})
	s.stack.up = func(context.Context, stack.Options) (*stack.UpResult, error) {
		close(started)
		<-release
		return &stack.UpResult{}, nil
	}
	errc := make(chan error, 1)
	go func() {
		_, err := c.StackUp(context.Background(), api.StackUpRequest{}, nil)
		errc <- err
	}()
	<-started
	if err := c.StackDown(context.Background()); err == nil || !strings.Contains(err.Error(), "409") {
		t.Fatalf("down during up: %v", err)
	}
	close(release)
	if err := <-errc; err != nil {
		t.Fatal(err)
	}
}

func TestKeysEndpoints(t *testing.T) {
	_, c, _ := stackServer(t)
	ctx := context.Background()
	nk, err := c.KeysCreate(ctx, api.KeyCreateRequest{Label: "editor", Models: []string{"m"}, TTLSeconds: 3600})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := apikey.Parse(nk.Key); err != nil || nk.Record.Label != "editor" || nk.Record.Expires == nil {
		t.Fatalf("create: %+v %v", nk, err)
	}
	recs, err := c.KeysList(ctx)
	if err != nil || len(recs) != 1 || recs[0].Hash == "" || strings.Contains(fmt.Sprint(recs), nk.Key) {
		t.Fatalf("list: %+v %v", recs, err)
	}
	rot, err := c.KeysRotate(ctx, "editor", time.Hour)
	if err != nil || rot.Key == nk.Key {
		t.Fatalf("rotate: %v", err)
	}
	if _, err := c.KeysRevoke(ctx, rot.Record.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := c.KeysRevoke(ctx, "../etc"); err == nil {
		t.Fatal("revoked a nonsense ref")
	}
	if _, err := c.KeysCreate(ctx, api.KeyCreateRequest{Label: "bad label!"}); err == nil || !strings.Contains(err.Error(), "400") {
		t.Fatalf("bad label: %v", err)
	}
}

func TestRequestBodyRules(t *testing.T) {
	s, _, _ := stackServer(t)
	h := s.Handler()
	for _, tc := range []struct {
		name, ct, body string
		want           int
	}{
		{"unknown field", "application/json", `{"label":"a","admin":true}`, http.StatusBadRequest},
		{"two objects", "application/json", `{"label":"a"}{"label":"b"}`, http.StatusBadRequest},
		{"form post", "application/x-www-form-urlencoded", `label=a`, http.StatusUnsupportedMediaType},
		{"too large", "application/json", `{"label":"` + strings.Repeat("a", api.MaxRequestBytes) + `"}`, http.StatusRequestEntityTooLarge},
	} {
		req := httptest.NewRequest(http.MethodPost, api.PathKeys, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", tc.ct)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("%s: %d %s", tc.name, rec.Code, rec.Body)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, api.PathStackUp, nil))
	if rec.Code != http.StatusMethodNotAllowed && rec.Code != http.StatusNotFound {
		t.Errorf("GET up: %d", rec.Code)
	}
}

func TestModelsEndpoints(t *testing.T) {
	s, c, root := stackServer(t)
	ctx := context.Background()
	if err := os.MkdirAll(filepath.Join(root, "models"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "models", "stories15M-q4_0.gguf"), []byte("GGUF"), 0o600); err != nil {
		t.Fatal(err)
	}
	list, err := c.Models(ctx)
	if err != nil || len(list.Catalog) == 0 || len(list.Installed) != 1 || list.Installed[0] != "stories15M-q4_0.gguf" {
		t.Fatalf("list %+v %v", list, err)
	}

	var lines []string
	res, err := c.ModelsPull(ctx, api.ModelsPullRequest{ID: "stories15m-q4_0"}, func(l string) { lines = append(lines, l) })
	if err != nil || res.Model != "stories15m-q4_0" || len(lines) != 1 || lines[0] != "stories15m-q4_0 50%" {
		t.Fatalf("pull %+v %q %v", res, lines, err)
	}
	if _, err := c.ModelsPull(ctx, api.ModelsPullRequest{ID: "../../etc/passwd"}, nil); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("unknown id: %v", err)
	}

	files, err := c.ModelsVerify(ctx, nil)
	if err != nil || len(files) != 1 || files[0].Status != models.VerifyUnknown {
		t.Fatalf("verify %+v %v", files, err)
	}
	s.stack.pulling.Lock()
	if _, err := c.ModelsVerify(ctx, nil); err == nil || !strings.Contains(err.Error(), "409") {
		t.Errorf("verify during a download: %v", err)
	}
	s.stack.pulling.Unlock()

	s.stack.pull = func(context.Context, string, *catalog.Catalog, string, models.PullOptions) (*models.Result, error) {
		return nil, models.ErrLicence
	}
	if _, err := c.ModelsPull(ctx, api.ModelsPullRequest{ID: "stories15m-q4_0"}, nil); err == nil || !strings.Contains(err.Error(), "licence") {
		t.Fatalf("licence: %v", err)
	}
}

func TestModelsPullBusy(t *testing.T) {
	s, c, _ := stackServer(t)
	release := make(chan struct{})
	started := make(chan struct{})
	s.stack.pull = func(context.Context, string, *catalog.Catalog, string, models.PullOptions) (*models.Result, error) {
		close(started)
		<-release
		return &models.Result{}, nil
	}
	errc := make(chan error, 1)
	go func() {
		_, err := c.ModelsPull(context.Background(), api.ModelsPullRequest{ID: "stories15m-q4_0"}, nil)
		errc <- err
	}()
	<-started
	if _, err := c.ModelsPull(context.Background(), api.ModelsPullRequest{ID: "stories15m-q4_0"}, nil); err == nil || !strings.Contains(err.Error(), "409") {
		t.Fatalf("second pull: %v", err)
	}
	close(release)
	if err := <-errc; err != nil {
		t.Fatal(err)
	}
}

func TestUpdateEndpoints(t *testing.T) {
	_, c, _ := stackServer(t)
	ctx := context.Background()
	st, err := c.UpdateStatus(ctx)
	if err != nil || st.Source != "built-in" || st.Published == "" {
		t.Fatalf("status %+v %v", st, err)
	}
	st, err = c.UpdateCheck(ctx)
	if err != nil || !strings.Contains(st.Error, "no signed catalog") {
		t.Fatalf("check %+v %v", st, err)
	}
}

func TestStorageEndpoints(t *testing.T) {
	s, c, _ := stackServer(t)
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "hobkeep") // a fresh hobkeep directory
	s.stack.home = func() (string, error) { return root, nil }
	ctx := context.Background()
	st, err := c.Storage(ctx)
	if err != nil || !st.Default || st.ModelsDir != filepath.Join(root, "models") {
		t.Fatalf("status %+v %v", st, err)
	}
	dir := filepath.Join(base, "drive")
	if st, err = c.SetModelsDir(ctx, dir); err != nil || st.Default || st.ModelsDir != dir {
		t.Fatalf("set %+v %v", st, err)
	}
	if _, err := c.SetModelsDir(ctx, "relative"); err == nil || !strings.Contains(err.Error(), "400") {
		t.Fatalf("relative: %v", err)
	}
	s.stack.pulling.Lock()
	_, err = c.SetModelsDir(ctx, filepath.Join(root, "models"))
	s.stack.pulling.Unlock()
	if err == nil || !strings.Contains(err.Error(), "409") {
		t.Fatalf("during a download: %v", err)
	}
}

func TestEgressEndpoint(t *testing.T) {
	s, c, root := stackServer(t)
	old := egressPoll
	egressPoll = 10 * time.Millisecond
	t.Cleanup(func() { egressPoll = old })
	dir := home.At(root).EgressLogs()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	l, err := egress.OpenLog(dir, egress.SourceDNS)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	now := time.Now()
	_ = l.Append(egress.Event{Time: now, Client: "probe", Dest: "evil.example", Decision: egress.Denied, Rule: "dns-not-allowlisted"})
	_ = l.Append(egress.Event{Time: now, Client: "open-webui", Dest: "llama-swap", Decision: egress.Allowed, Rule: "dns-allowlisted"})
	_ = l.Append(egress.Event{Time: now.Add(-3 * time.Hour), Client: "old", Dest: "old.example", Decision: egress.Denied, Rule: "r"})

	collect := func(q client.EgressQuery) []string {
		t.Helper()
		var got []string
		if err := c.Egress(context.Background(), q, func(e egress.Event) error { got = append(got, e.Dest); return nil }); err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := collect(client.EgressQuery{Since: time.Hour}); len(got) != 1 || got[0] != "evil.example" {
		t.Errorf("denied, last hour: %v", got)
	}
	if got := collect(client.EgressQuery{All: true}); len(got) != 3 {
		t.Errorf("all, since 0: %v", got)
	}

	// Following: a new event arrives on the open stream.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	seen := make(chan string, 4)
	done := make(chan error, 1)
	go func() {
		done <- c.Egress(ctx, client.EgressQuery{Since: time.Hour, Follow: true}, func(e egress.Event) error { seen <- e.Dest; return nil })
	}()
	if d := <-seen; d != "evil.example" {
		t.Fatalf("first %s", d)
	}
	_ = l.Append(egress.Event{Time: time.Now(), Client: "probe", Dest: "new.example", Decision: egress.Denied, Rule: "dns-not-allowlisted"})
	select {
	case d := <-seen:
		if d != "new.example" {
			t.Fatalf("followed %s", d)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("new event not streamed")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("after cancel: %v", err)
	}

	// Bad queries and the stream cap.
	h := s.Handler()
	for _, q := range []string{"all=maybe", "since=-1", "since=x", "follow=2"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, api.PathEgress+"?"+q, nil))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", q, rec.Code)
		}
	}
	for range maxEgressWatchers {
		s.egressSlots <- struct{}{}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, api.PathEgress, nil))
	if rec.Code != http.StatusTooManyRequests {
		t.Errorf("over the cap: %d", rec.Code)
	}
}

func TestDoctorEndpoint(t *testing.T) {
	s, c, _ := stackServer(t)
	rep, err := c.Doctor(context.Background(), true)
	if err != nil || len(rep.Results) == 0 {
		t.Fatalf("%+v %v", rep, err)
	}
	ids := map[string]doctor.Status{}
	for _, r := range rep.Results {
		ids[r.ID] = r.Status
	}
	// The fake Docker reports rootful and no containers.
	if ids["docker"] != doctor.Warn || ids["containers"] != doctor.Skip || ids["home"] == "" {
		t.Errorf("%+v", ids)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, api.PathDoctor+"?skip_egress=maybe", nil))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("bad query: %d", rec.Code)
	}
	s.stack.busy.Lock()
	_, err = c.Doctor(context.Background(), true)
	s.stack.busy.Unlock()
	if err == nil || !strings.Contains(err.Error(), "409") {
		t.Errorf("during up: %v", err)
	}
}

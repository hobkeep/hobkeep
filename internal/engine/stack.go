package engine

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/hobkeep/hobkeep/internal/api"
	"github.com/hobkeep/hobkeep/internal/apikey"
	"github.com/hobkeep/hobkeep/internal/bundle"
	"github.com/hobkeep/hobkeep/internal/catalog"
	"github.com/hobkeep/hobkeep/internal/dockercli"
	"github.com/hobkeep/hobkeep/internal/doctor"
	"github.com/hobkeep/hobkeep/internal/home"
	"github.com/hobkeep/hobkeep/internal/install"
	"github.com/hobkeep/hobkeep/internal/models"
	"github.com/hobkeep/hobkeep/internal/stack"
	"github.com/hobkeep/hobkeep/internal/storage"
)

// stackDeps is what the stack and key endpoints need; tests replace it.
type stackDeps struct {
	home       func() (string, error)
	docker     func(context.Context) (stack.Docker, error)
	executable func() (string, error)
	up         func(context.Context, stack.Options) (*stack.UpResult, error)
	down       func(context.Context, stack.Docker, string) error
	status     func(context.Context, stack.Docker) ([]stack.ServiceStatus, error)
	// agent is the state of the native model runtime; nil without one.
	agent func(context.Context) string

	// busy serialises up and down: one at a time, a second gets 409.
	busy sync.Mutex
	// chatKey guards the making of the chat page's key.
	chatKey sync.Mutex
	// games serialises changes to the list of games.
	games sync.Mutex
	// pulling serialises model downloads.
	pulling sync.Mutex
	// catalog and pull are the model catalog and downloader.
	catalog func(root string) (*catalog.Catalog, error)
	// check refreshes the signed catalog; checking serialises it, and
	// autoCheck runs it daily.
	check     func(ctx context.Context, root string) (bundle.Status, error)
	checking  sync.Mutex
	autoCheck bool
	// sampleLoad turns the load samples for the dashboards on.
	sampleLoad bool
	pull       func(context.Context, string, *catalog.Catalog, string, models.PullOptions) (*models.Result, error)
}

func defaultStackDeps() *stackDeps {
	return &stackDeps{
		home: home.Default,
		docker: waitForDocker(func(ctx context.Context) (stack.Docker, error) { return dockercli.Find(ctx) },
			time.Now().Add(dockerGrace), time.Second),
		executable: os.Executable,
		up:         stack.Up,
		down:       stack.Down,
		status:     stack.Status,
		agent:      agentState,
		catalog: func(root string) (*catalog.Catalog, error) {
			c, _, _, err := bundle.Catalog(root, time.Now())
			return c, err
		},
		check: func(ctx context.Context, root string) (bundle.Status, error) {
			return bundle.Check(ctx, root, bundle.Options{})
		},
		autoCheck:  true,
		sampleLoad: true,
		pull:       models.Pull,
	}
}

const (
	// dockerGrace is how long after the engine starts Docker may still be
	// starting. Both start at boot, and the engine is ready first.
	dockerGrace = time.Minute
	// dockerWait caps the wait for requests whose client gives up after 30
	// seconds (all but up).
	dockerWait = 20 * time.Second
)

// waitForDocker makes find retry while the daemon does not answer, until
// the deadline. After that, or for any other error, it fails at once.
func waitForDocker(find func(context.Context) (stack.Docker, error), until time.Time, every time.Duration) func(context.Context) (stack.Docker, error) {
	return func(ctx context.Context) (stack.Docker, error) {
		for {
			d, err := find(ctx)
			if err == nil {
				return d, nil
			}
			if !errors.Is(err, dockercli.ErrNotReachable) || !time.Now().Before(until) {
				return nil, err
			}
			select {
			case <-ctx.Done():
				return nil, err
			case <-time.After(every):
			}
		}
	}
}

func (s *Server) routeStack(mux *http.ServeMux) {
	mux.HandleFunc("POST "+api.PathStackUp, s.handleUp)
	mux.HandleFunc("POST "+api.PathStackDown, s.handleDown)
	mux.HandleFunc("GET "+api.PathStackStatus, s.handleStatus)
	mux.HandleFunc("GET "+api.PathModels, s.handleModels)
	mux.HandleFunc("POST "+api.PathModelsPull, s.handleModelsPull)
	mux.HandleFunc("POST "+api.PathModelsVerify, s.handleModelsVerify)
	mux.HandleFunc("GET "+api.PathEgress, s.handleEgress)
	mux.HandleFunc("GET "+api.PathLogs, s.handleLogs)
	mux.HandleFunc("GET "+api.PathDoctor, s.handleDoctor)
	mux.HandleFunc("GET "+api.PathChatModels, s.handleChatModels)
	mux.HandleFunc("POST "+api.PathChat, s.handleChat)
	mux.HandleFunc("GET "+api.PathStorage, s.handleStorage)
	mux.HandleFunc("POST "+api.PathStorageModelsDir, s.handleStorageModelsDir)
	mux.HandleFunc("GET "+api.PathGame, s.handleGame)
	mux.HandleFunc("POST "+api.PathGameList, s.handleGameList)
	mux.HandleFunc("POST "+api.PathGamePause, s.handleGamePause)
	mux.HandleFunc("POST "+api.PathGameResume, s.handleGameResume)
	mux.HandleFunc("GET "+api.PathUpdate, s.handleUpdateStatus)
	mux.HandleFunc("POST "+api.PathUpdateCheck, s.handleUpdateCheck)
	mux.HandleFunc("GET "+api.PathKeys, s.handleKeysList)
	mux.HandleFunc("POST "+api.PathKeys, s.handleKeysCreate)
	mux.HandleFunc("POST "+api.PathKeys+"/{ref}/revoke", s.handleKeysRevoke)
	mux.HandleFunc("POST "+api.PathKeys+"/{ref}/rotate", s.handleKeysRotate)
}

// decodeBody reads one JSON object of at most api.MaxRequestBytes with no
// unknown fields. An empty body decodes to the zero value.
func decodeBody(w http.ResponseWriter, r *http.Request, v any) bool {
	if r.ContentLength != 0 {
		mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || mt != "application/json" {
			writeJSON(w, http.StatusUnsupportedMediaType, api.ErrorResponse{Error: "Content-Type must be application/json"})
			return false
		}
	}
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, api.MaxRequestBytes))
	if err != nil {
		writeJSON(w, http.StatusRequestEntityTooLarge, api.ErrorResponse{Error: "request body too large"})
		return false
	}
	if len(bytes.TrimSpace(b)) == 0 {
		return true
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeJSON(w, http.StatusBadRequest, api.ErrorResponse{Error: "bad request body: " + err.Error()})
		return false
	}
	if dec.More() {
		writeJSON(w, http.StatusBadRequest, api.ErrorResponse{Error: "bad request body: trailing data"})
		return false
	}
	return true
}

func (s *Server) handleUp(w http.ResponseWriter, r *http.Request) {
	req := api.StackUpRequest{Port: 7000, Subnet: stack.DefaultSubnet.String(), AdminEmail: "admin@hobkeep.localhost"}
	if !decodeBody(w, r, &req) {
		return
	}
	pfx, err := netip.ParsePrefix(req.Subnet)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, api.ErrorResponse{Error: "subnet: " + err.Error()})
		return
	}
	if !s.stack.busy.TryLock() {
		writeJSON(w, http.StatusConflict, api.ErrorResponse{Error: "another up or down is in progress"})
		return
	}
	release := sync.OnceFunc(s.stack.busy.Unlock)
	defer release()

	root, err := s.stack.home()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, api.ErrorResponse{Error: err.Error()})
		return
	}
	// Up may wait for Docker, then takes minutes: no write deadline.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
	d, err := s.stack.docker(r.Context())
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, api.ErrorResponse{Error: err.Error()})
		return
	}
	exe, err := s.stack.executable()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, api.ErrorResponse{Error: err.Error()})
		return
	}

	// Up takes minutes: no write deadline, progress flushed line by line.
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})
	h := w.Header()
	h.Set("Content-Type", "application/x-ndjson")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	ev := &eventWriter{w: w, rc: rc, line: func(l string) any { return api.StackEvent{Progress: l} }}

	// The stack outlives the request: a client that disconnects does not
	// leave a half-started stack behind.
	ctx := context.WithoutCancel(r.Context())
	res, err := s.stack.up(ctx, stack.Options{
		Root: root, Port: req.Port, Subnet: pfx, AdminEmail: req.AdminEmail, Dashboards: req.Dashboards,
		Docker: d, Executable: exe, Out: ev,
	})
	ev.flushPartial()
	release() // first, so that the client's next request is not refused
	if err != nil {
		ev.send(api.StackEvent{Error: err.Error()})
		return
	}
	ev.send(api.StackEvent{Result: res})
}

// eventWriter turns progress output into NDJSON event lines.
type eventWriter struct {
	mu   sync.Mutex
	w    io.Writer
	rc   *http.ResponseController
	buf  []byte
	line func(string) any // wraps one progress line as an event
}

func (e *eventWriter) Write(p []byte) (int, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.buf = append(e.buf, p...)
	for {
		i := bytes.IndexByte(e.buf, '\n')
		if i < 0 {
			break
		}
		e.sendLocked(e.line(string(e.buf[:i])))
		e.buf = e.buf[i+1:]
	}
	return len(p), nil
}

func (e *eventWriter) flushPartial() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.buf) > 0 {
		e.sendLocked(e.line(string(e.buf)))
		e.buf = nil
	}
}

func (e *eventWriter) send(ev any) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.sendLocked(ev)
}

func (e *eventWriter) sendLocked(ev any) {
	b, err := json.Marshal(ev)
	if err != nil {
		return
	}
	_, _ = e.w.Write(append(b, '\n'))
	_ = e.rc.Flush()
}

func (s *Server) handleDown(w http.ResponseWriter, r *http.Request) {
	if !decodeBody(w, r, &struct{}{}) {
		return
	}
	if !s.stack.busy.TryLock() {
		writeJSON(w, http.StatusConflict, api.ErrorResponse{Error: "another up or down is in progress"})
		return
	}
	defer s.stack.busy.Unlock()
	root, err := s.stack.home()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, api.ErrorResponse{Error: err.Error()})
		return
	}
	dctx, cancel := context.WithTimeout(r.Context(), dockerWait)
	defer cancel()
	d, err := s.stack.docker(dctx)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, api.ErrorResponse{Error: err.Error()})
		return
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(5 * time.Minute))
	if err := s.stack.down(context.WithoutCancel(r.Context()), d, root); err != nil {
		writeJSON(w, http.StatusInternalServerError, api.ErrorResponse{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, api.StackDownResponse{Status: "down"})
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	dctx, cancel := context.WithTimeout(r.Context(), dockerWait)
	defer cancel()
	d, err := s.stack.docker(dctx)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, api.ErrorResponse{Error: err.Error()})
		return
	}
	rows, err := s.stack.status(r.Context(), d)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, api.ErrorResponse{Error: err.Error()})
		return
	}
	if root, err := s.stack.home(); err == nil {
		if r, ok := nativeRow(r.Context(), root, s.stack.agent); ok {
			rows = append(rows, r)
		}
	}
	if rows == nil {
		rows = []stack.ServiceStatus{}
	}
	writeJSON(w, http.StatusOK, rows)
}

func (s *Server) keyStore() (*apikey.Store, error) {
	root, err := s.stack.home()
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(root); err != nil {
		return nil, errors.New("hobkeep is not set up yet: run hobkeep up first")
	}
	return apikey.NewStore(home.At(root).EdgeKeys()), nil
}

// keyError answers a key-store failure. The store's errors are about the
// request (bad label, unknown key) or the file; both are safe to show the
// caller, who can already read the store's owner's decisions.
func keyError(w http.ResponseWriter, err error) {
	writeJSON(w, http.StatusBadRequest, api.ErrorResponse{Error: err.Error()})
}

func (s *Server) handleKeysList(w http.ResponseWriter, _ *http.Request) {
	st, err := s.keyStore()
	if err != nil {
		keyError(w, err)
		return
	}
	recs, err := st.List()
	if err != nil {
		keyError(w, err)
		return
	}
	if recs == nil {
		recs = []apikey.Record{}
	}
	writeJSON(w, http.StatusOK, recs)
}

func (s *Server) handleKeysCreate(w http.ResponseWriter, r *http.Request) {
	var req api.KeyCreateRequest
	if !decodeBody(w, r, &req) {
		return
	}
	if req.TTLSeconds < 0 || req.TTLSeconds > 3650*24*3600 {
		keyError(w, fmt.Errorf("ttl_seconds out of range"))
		return
	}
	st, err := s.keyStore()
	if err != nil {
		keyError(w, err)
		return
	}
	tok, rec, err := st.Create(apikey.CreateOptions{
		Label: req.Label, Models: req.Models, Routes: req.Routes,
		RatePerMin: req.RatePerMin, TTL: time.Duration(req.TTLSeconds) * time.Second,
	})
	if err != nil {
		keyError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, api.NewKeyResponse{Key: tok.String(), Record: rec})
}

func (s *Server) handleKeysRevoke(w http.ResponseWriter, r *http.Request) {
	if !decodeBody(w, r, &struct{}{}) {
		return
	}
	st, err := s.keyStore()
	if err != nil {
		keyError(w, err)
		return
	}
	rec, err := st.Revoke(r.PathValue("ref"))
	if err != nil {
		keyError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

func (s *Server) handleKeysRotate(w http.ResponseWriter, r *http.Request) {
	var req api.KeyRotateRequest
	if !decodeBody(w, r, &req) {
		return
	}
	if req.GraceSeconds < 0 || req.GraceSeconds > 30*24*3600 {
		keyError(w, fmt.Errorf("grace_seconds out of range"))
		return
	}
	st, err := s.keyStore()
	if err != nil {
		keyError(w, err)
		return
	}
	tok, rec, err := st.Rotate(r.PathValue("ref"), time.Duration(req.GraceSeconds)*time.Second)
	if err != nil {
		keyError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, api.NewKeyResponse{Key: tok.String(), Record: rec})
}

func (s *Server) handleModels(w http.ResponseWriter, _ *http.Request) {
	root, err := s.stack.home()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, api.ErrorResponse{Error: err.Error()})
		return
	}
	cat, err := s.stack.catalog(root)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, api.ErrorResponse{Error: err.Error()})
		return
	}
	resp := api.ModelsResponse{Installed: []string{}, Catalog: cat.Models}
	dir, err := storage.ModelsDir(root)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, api.ErrorResponse{Error: err.Error()})
		return
	}
	if ms, err := stack.ScanModels(dir); err == nil {
		for _, m := range ms {
			resp.Installed = append(resp.Installed, m.File)
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleModelsPull(w http.ResponseWriter, r *http.Request) {
	var req api.ModelsPullRequest
	if !decodeBody(w, r, &req) {
		return
	}
	root, err := s.stack.home()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, api.ErrorResponse{Error: err.Error()})
		return
	}
	cat, err := s.stack.catalog(root)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, api.ErrorResponse{Error: err.Error()})
		return
	}
	if _, ok := cat.Model(req.ID); !ok {
		writeJSON(w, http.StatusNotFound, api.ErrorResponse{Error: fmt.Sprintf("no model %q in the catalog", req.ID)})
		return
	}
	if !s.stack.pulling.TryLock() {
		writeJSON(w, http.StatusConflict, api.ErrorResponse{Error: "another download or a verify is in progress"})
		return
	}
	release := sync.OnceFunc(s.stack.pulling.Unlock)
	defer release()
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})
	h := w.Header()
	h.Set("Content-Type", "application/x-ndjson")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	ev := &eventWriter{w: w, rc: rc, line: func(l string) any { return api.ModelsEvent{Progress: l} }}
	// A download stops with its client: a partial file stays and resumes
	// on the next pull.
	res, err := s.stack.pull(r.Context(), root, cat, req.ID, models.PullOptions{
		AcceptLicence: req.AcceptLicence,
		Progress:      func(l string) { _, _ = ev.Write([]byte(l + "\n")) },
	})
	release() // first, so that the client's next request is not refused
	if err != nil {
		ev.send(api.ModelsEvent{Error: err.Error()})
		return
	}
	ev.send(api.ModelsEvent{Result: res})
}

// handleModelsVerify re-hashes the installed models. It shares the download
// lock: a file being replaced would look changed.
func (s *Server) handleModelsVerify(w http.ResponseWriter, r *http.Request) {
	root, err := s.stack.home()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, api.ErrorResponse{Error: err.Error()})
		return
	}
	if !s.stack.pulling.TryLock() {
		writeJSON(w, http.StatusConflict, api.ErrorResponse{Error: "a download or another verify is in progress"})
		return
	}
	release := sync.OnceFunc(s.stack.pulling.Unlock)
	defer release()
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})
	h := w.Header()
	h.Set("Content-Type", "application/x-ndjson")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	ev := &eventWriter{w: w, rc: rc, line: func(l string) any { return api.ModelsEvent{Progress: l} }}
	files, err := models.Verify(r.Context(), root, func(l string) { _, _ = ev.Write([]byte(l + "\n")) })
	release() // first, so that the client's next request is not refused
	if err != nil {
		ev.send(api.ModelsEvent{Error: err.Error()})
		return
	}
	ev.send(api.ModelsEvent{Verified: &api.ModelsVerifyResponse{Files: files}})
}

func (s *Server) handleStorage(w http.ResponseWriter, _ *http.Request) {
	root, err := s.stack.home()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, api.ErrorResponse{Error: err.Error()})
		return
	}
	st, err := storage.Describe(root)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, api.ErrorResponse{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// handleStorageModelsDir changes the models folder. It waits for nothing:
// with a download, an up or a down running it answers 409.
func (s *Server) handleStorageModelsDir(w http.ResponseWriter, r *http.Request) {
	var req api.StorageModelsDirRequest
	if !decodeBody(w, r, &req) {
		return
	}
	root, err := s.stack.home()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, api.ErrorResponse{Error: err.Error()})
		return
	}
	if !s.stack.busy.TryLock() {
		writeJSON(w, http.StatusConflict, api.ErrorResponse{Error: "the stack is starting or stopping"})
		return
	}
	defer s.stack.busy.Unlock()
	if !s.stack.pulling.TryLock() {
		writeJSON(w, http.StatusConflict, api.ErrorResponse{Error: "a download is in progress"})
		return
	}
	defer s.stack.pulling.Unlock()
	if _, err := install.SetModelsDir(root, req.Path); err != nil {
		writeJSON(w, http.StatusBadRequest, api.ErrorResponse{Error: err.Error()})
		return
	}
	st, err := storage.Describe(root)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, api.ErrorResponse{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// handleDoctor runs the checks that need the engine's view: its hobkeep
// directory and its Docker. The CLI adds the socket check.
func (s *Server) handleDoctor(w http.ResponseWriter, r *http.Request) {
	skip, err := strconv.ParseBool(cmp.Or(r.URL.Query().Get("skip_egress"), "false"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, api.ErrorResponse{Error: "skip_egress takes true or false"})
		return
	}
	root, err := s.stack.home()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, api.ErrorResponse{Error: err.Error()})
		return
	}
	if !s.stack.busy.TryLock() {
		writeJSON(w, http.StatusConflict, api.ErrorResponse{Error: "the stack is starting or stopping"})
		return
	}
	defer s.stack.busy.Unlock()
	env := doctor.Env{Root: root, SkipEgress: skip}
	dctx, cancel := context.WithTimeout(r.Context(), dockerWait)
	defer cancel()
	if d, err := s.stack.docker(dctx); err == nil {
		env.Docker = d
	}
	if doctor.InWSL() {
		env.WSLConf = func() ([]byte, error) { return os.ReadFile("/etc/wsl.conf") }
	}
	writeJSON(w, http.StatusOK, doctor.Run(r.Context(), env))
}

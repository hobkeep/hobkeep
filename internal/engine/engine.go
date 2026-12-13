// Package engine implements the hobkeep engine: the long-running process that
// owns runtime state and is reached by the CLI and TUI only through the local
// API defined in package api.
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"time"

	"github.com/hobkeep/hobkeep/internal/api"
	"github.com/hobkeep/hobkeep/internal/buildinfo"
	"github.com/hobkeep/hobkeep/internal/hardware"
)

const (
	maxHeaderBytes  = 16 << 10
	hardwareTimeout = 28 * time.Second
)

// Server serves the local engine API.
type Server struct {
	info buildinfo.Info
	http *http.Server
	// hardware is the detection source; tests replace it with fixtures.
	hardware hardware.Sources
	stack    *stackDeps
	// egressSlots caps concurrent egress streams.
	egressSlots chan struct{}
}

// New returns an engine API server reporting the given build info.
func New(info buildinfo.Info) *Server {
	s := &Server{info: info, hardware: hardware.DefaultSources(), stack: defaultStackDeps(), egressSlots: make(chan struct{}, maxEgressWatchers)}
	s.http = &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    maxHeaderBytes,
	}
	return s
}

// Handler returns the HTTP handler for the engine API.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc(api.PathHealth, getOnly(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, api.HealthResponse{Status: "ok"})
	}))
	mux.HandleFunc(api.PathVersion, getOnly(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, api.VersionResponse{APIVersion: api.Version, Engine: s.info})
	}))
	mux.HandleFunc(api.PathHardware, getOnly(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), hardwareTimeout)
		defer cancel()
		writeJSON(w, http.StatusOK, hardware.Detect(ctx, s.hardware))
	}))
	s.routeStack(mux)
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusNotFound, api.ErrorResponse{Error: "not found"})
	})
	return mux
}

// Serve accepts connections on ln until ctx is cancelled, then shuts down
// gracefully. It returns nil after a clean shutdown.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	errc := make(chan error, 1)
	go func() { errc <- s.http.Serve(ln) }()
	go s.updateLoop(ctx)
	go s.loadLoop(ctx)

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := s.http.Shutdown(shutdownCtx); err != nil {
			return err
		}
		if err := <-errc; err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
}

func getOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			writeJSON(w, http.StatusMethodNotAllowed, api.ErrorResponse{Error: "method not allowed"})
			return
		}
		h(w, r)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

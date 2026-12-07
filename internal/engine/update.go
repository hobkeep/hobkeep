package engine

import (
	"context"
	"net/http"
	"time"

	"github.com/hobkeep/hobkeep/internal/api"
	"github.com/hobkeep/hobkeep/internal/bundle"
)

// updateEvery is how often the engine checks the signed catalog; the
// first check runs updateDelay after start.
const (
	updateEvery = 24 * time.Hour
	updateDelay = 10 * time.Minute
)

func (s *Server) updateStatus(root string) api.UpdateStatus {
	cat, src, stale, err := bundle.Catalog(root, time.Now())
	st, _ := bundle.ReadStatus(root)
	out := api.UpdateStatus{Configured: bundle.Configured(), Source: src, Stale: stale, Bundle: st}
	if err == nil {
		out.Published = cat.Published
	}
	return out
}

func (s *Server) handleUpdateStatus(w http.ResponseWriter, _ *http.Request) {
	root, err := s.stack.home()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, api.ErrorResponse{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, s.updateStatus(root))
}

func (s *Server) handleUpdateCheck(w http.ResponseWriter, r *http.Request) {
	var req struct{}
	if !decodeBody(w, r, &req) {
		return
	}
	root, err := s.stack.home()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, api.ErrorResponse{Error: err.Error()})
		return
	}
	if !s.stack.checking.TryLock() {
		writeJSON(w, http.StatusConflict, api.ErrorResponse{Error: "a check is already running"})
		return
	}
	defer s.stack.checking.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	_, cerr := s.stack.check(ctx, root)
	out := s.updateStatus(root)
	if cerr != nil {
		out.Error = cerr.Error()
	}
	writeJSON(w, http.StatusOK, out)
}

// updateLoop checks the signed catalog daily while the engine runs. A
// failed check keeps the last good catalog and is recorded in its status.
func (s *Server) updateLoop(ctx context.Context) {
	if s.stack == nil || !s.stack.autoCheck || !bundle.Configured() {
		return
	}
	t := time.NewTimer(updateDelay)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if root, err := s.stack.home(); err == nil && s.stack.checking.TryLock() {
			cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
			_, _ = s.stack.check(cctx, root)
			cancel()
			s.stack.checking.Unlock()
		}
		t.Reset(updateEvery)
	}
}

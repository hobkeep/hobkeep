package engine

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/hobkeep/hobkeep/internal/api"
	"github.com/hobkeep/hobkeep/internal/stack"
)

func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	v := r.URL.Query()
	q := stack.LogQuery{Service: v.Get("service")}
	var err error
	if q.Lines, err = strconv.Atoi(v.Get("lines")); err != nil || q.Lines < 1 || q.Lines > stack.MaxLogLines {
		writeJSON(w, http.StatusBadRequest, api.ErrorResponse{Error: "query: lines must be 1 to " + strconv.Itoa(stack.MaxLogLines)})
		return
	}
	if t := v.Get("since"); t != "" {
		if q.Since, err = time.Parse(time.RFC3339Nano, t); err != nil {
			writeJSON(w, http.StatusBadRequest, api.ErrorResponse{Error: "query: since takes an RFC 3339 time"})
			return
		}
	}
	dctx, cancel := context.WithTimeout(r.Context(), dockerWait)
	defer cancel()
	d, err := s.stack.docker(dctx)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, api.ErrorResponse{Error: err.Error()})
		return
	}
	lines, err := stack.Logs(dctx, d, q)
	if err != nil {
		code := http.StatusInternalServerError
		if errors.Is(err, stack.ErrNoService) {
			code = http.StatusNotFound
		}
		writeJSON(w, code, api.ErrorResponse{Error: err.Error()})
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-store")
	enc := json.NewEncoder(w)
	for _, l := range lines {
		if enc.Encode(l) != nil {
			return
		}
	}
}

package engine

import (
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/hobkeep/hobkeep/internal/api"
	"github.com/hobkeep/hobkeep/internal/egress"
	"github.com/hobkeep/hobkeep/internal/home"
)

const (
	// maxEgressWatchers caps concurrent egress streams.
	maxEgressWatchers = 8
	// egressHeartbeat is how often a quiet followed stream sends an empty
	// line, so a dead client is noticed and proxies keep it open.
	egressHeartbeat = 15 * time.Second
	defaultSince    = time.Hour
)

// egressPoll is how often a followed stream checks for events (tests).
var egressPoll = egress.PollInterval

// handleEgress streams egress events from the engine's own logs, which
// under the service user only the engine can read.
func (s *Server) handleEgress(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	parseBool := func(k string) (bool, bool) {
		v := q.Get(k)
		if v == "" {
			return false, true
		}
		b, err := strconv.ParseBool(v)
		return b, err == nil
	}
	all, ok1 := parseBool("all")
	follow, ok2 := parseBool("follow")
	since := defaultSince
	ok3 := true
	if v := q.Get("since"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		ok3 = err == nil && n >= 0 && n <= 366*24*3600
		since = time.Duration(n) * time.Second
	}
	if !ok1 || !ok2 || !ok3 {
		writeJSON(w, http.StatusBadRequest, api.ErrorResponse{Error: "query: all and follow take true or false; since takes seconds"})
		return
	}
	root, err := s.stack.home()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, api.ErrorResponse{Error: err.Error()})
		return
	}
	select {
	case s.egressSlots <- struct{}{}:
		defer func() { <-s.egressSlots }()
	default:
		writeJSON(w, http.StatusTooManyRequests, api.ErrorResponse{Error: "too many egress streams open"})
		return
	}

	f := egress.Filter{DeniedOnly: !all}
	if since > 0 {
		f.Since = time.Now().Add(-since)
	}
	rd := egress.NewReader(home.At(root).EgressLogs(), f)

	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})
	h := w.Header()
	h.Set("Content-Type", "application/x-ndjson")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	enc := json.NewEncoder(w)
	send := func(l api.EgressLine) bool {
		// Each write gets its own deadline so a stalled reader cannot
		// hold the stream forever.
		_ = rc.SetWriteDeadline(time.Now().Add(30 * time.Second))
		if err := enc.Encode(l); err != nil {
			return false
		}
		return rc.Flush() == nil
	}

	t := time.NewTicker(egressPoll)
	defer t.Stop()
	quiet := time.Now()
	for {
		evs, err := rd.Poll()
		for i := range evs {
			if !send(api.EgressLine{Event: &evs[i]}) {
				return
			}
			quiet = time.Now()
		}
		if err != nil {
			send(api.EgressLine{Error: err.Error()})
			return
		}
		if !follow {
			return
		}
		if time.Since(quiet) >= egressHeartbeat {
			if !send(api.EgressLine{}) {
				return
			}
			quiet = time.Now()
		}
		select {
		case <-r.Context().Done():
			return
		case <-t.C:
		}
	}
}

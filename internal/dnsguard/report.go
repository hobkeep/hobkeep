package dnsguard

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/hobkeep/hobkeep/internal/egress"
)

// Reporting limits. A container trying to exfiltrate over DNS can send
// thousands of unique names a second. Every one is refused, but the log
// records the first deniedBurst per second per client and a count of the
// rest, so the log stays useful and the disk stays bounded.
const (
	deniedBurst     = 50
	allowedDedupe   = time.Minute
	flushInterval   = 10 * time.Second
	maxTrackedPairs = 8192
)

// Rules recorded on events.
const (
	ruleNotAllowlisted = "dns-not-allowlisted"
	ruleAllowlisted    = "dns-allowlisted"
	ruleSuppressed     = "dns-not-allowlisted-suppressed"
)

type reporter struct {
	sink eventSink
	log  *slog.Logger

	mu         sync.Mutex
	window     map[string]*clientWindow // client -> denials this second
	suppressed map[string]int           // client -> denials not logged
	seen       map[[3]string]time.Time  // allowed (client, name, type) -> last logged
}

type clientWindow struct {
	start time.Time
	n     int
}

func newReporter(sink eventSink, log *slog.Logger) *reporter {
	return &reporter{
		sink: sink, log: log,
		window:     map[string]*clientWindow{},
		suppressed: map[string]int{},
		seen:       map[[3]string]time.Time{},
	}
}

func (r *reporter) denied(client, name, qtype string, now time.Time) {
	r.mu.Lock()
	w := r.window[client]
	if w == nil || now.Sub(w.start) >= time.Second {
		if len(r.window) >= maxTrackedPairs {
			clear(r.window)
		}
		w = &clientWindow{start: now}
		r.window[client] = w
	}
	w.n++
	if w.n > deniedBurst {
		r.suppressed[client]++
		r.mu.Unlock()
		return
	}
	r.mu.Unlock()
	r.write(egress.Event{Time: now, Client: client, Dest: name, QType: qtype, Decision: egress.Denied, Rule: ruleNotAllowlisted})
}

func (r *reporter) allowed(client, name, qtype string, now time.Time) {
	k := [3]string{client, name, qtype}
	r.mu.Lock()
	if last, ok := r.seen[k]; ok && now.Sub(last) < allowedDedupe {
		r.mu.Unlock()
		return
	}
	if len(r.seen) >= maxTrackedPairs {
		clear(r.seen)
	}
	r.seen[k] = now
	r.mu.Unlock()
	r.write(egress.Event{Time: now, Client: client, Dest: name, QType: qtype, Decision: egress.Allowed, Rule: ruleAllowlisted})
}

// flush writes one event per client whose denials were suppressed.
func (r *reporter) flush(now time.Time) {
	r.mu.Lock()
	sup := r.suppressed
	r.suppressed = map[string]int{}
	r.mu.Unlock()
	for client, n := range sup {
		r.write(egress.Event{Time: now, Client: client, Dest: "*", Decision: egress.Denied, Rule: ruleSuppressed, Count: n,
			Note: "more denied queries than the log records per second; possible DNS exfiltration"})
	}
}

func (r *reporter) write(e egress.Event) {
	if err := r.sink.Append(e); err != nil {
		r.log.Error("writing egress event", "err", err)
	}
}

func (r *reporter) run(ctx context.Context) {
	t := time.NewTicker(flushInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			r.flush(time.Now())
			return
		case now := <-t.C:
			r.flush(now)
		}
	}
}

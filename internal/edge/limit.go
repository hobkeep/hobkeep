package edge

import (
	"math"
	"sync"
	"time"
)

// limiter is a token bucket per key id. The bucket holds a minute's worth
// of requests and refills continuously, so a key at 60/min can burst 60
// and then sustain one a second.
type limiter struct {
	mu      sync.Mutex
	buckets map[string]*bucket
}

type bucket struct {
	tokens float64
	last   time.Time
	rate   int
}

func newLimiter() *limiter { return &limiter{buckets: map[string]*bucket{}} }

// allow takes one token for id at perMin. When the bucket is empty it
// returns false and how long until a token is available.
func (l *limiter) allow(id string, perMin int, now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.buckets[id]
	if b == nil || b.rate != perMin {
		b = &bucket{tokens: float64(perMin), last: now, rate: perMin}
		l.buckets[id] = b
	}
	perSec := float64(perMin) / 60
	if el := now.Sub(b.last).Seconds(); el > 0 {
		b.tokens = math.Min(float64(perMin), b.tokens+el*perSec)
	}
	b.last = now
	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}
	wait := time.Duration((1 - b.tokens) / perSec * float64(time.Second))
	return false, wait
}

// prune drops buckets for ids not in keep, so revoked keys don't pin memory.
func (l *limiter) prune(keep func(string) bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for id := range l.buckets {
		if !keep(id) {
			delete(l.buckets, id)
		}
	}
}

package dispatcher

import (
	"sync"
	"time"

	"github.com/zt4ff/gokue/v2/config"
)

// limiter enforces one config.Limit: a concurrency cap and a token bucket.
type limiter struct {
	lim     config.Limit
	running int
	tokens  float64
	last    time.Time
}

// limiters holds the limiters keyed by job name. A nil *limiters limits
// nothing.
type limiters struct {
	mu sync.Mutex
	m  map[string]*limiter
}

func newLimiters(cfg map[string]config.Limit) *limiters {
	if len(cfg) == 0 {
		return nil
	}
	l := &limiters{m: make(map[string]*limiter, len(cfg))}
	for name, lim := range cfg {
		if lim.Burst < 1 {
			lim.Burst = 1
		}
		l.m[name] = &limiter{lim: lim, tokens: float64(lim.Burst)}
	}
	return l
}

// check reports whether an attempt of name may start at now and, if
// acquire is set, takes the slot and token for it. When it may not, retryAt
// is when a rate token will be available, or zero if it waits for a running
// attempt to release.
func (l *limiters) check(name string, now time.Time, acquire bool) (ok bool, retryAt time.Time) {
	if l == nil {
		return true, time.Time{}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	lim := l.m[name]
	if lim == nil {
		return true, time.Time{}
	}
	if lim.lim.Concurrency > 0 && lim.running >= lim.lim.Concurrency {
		return false, time.Time{}
	}
	if lim.lim.Rate > 0 {
		if !lim.last.IsZero() {
			lim.tokens += now.Sub(lim.last).Seconds() * lim.lim.Rate
			if max := float64(lim.lim.Burst); lim.tokens > max {
				lim.tokens = max
			}
		}
		lim.last = now
		if lim.tokens < 1 {
			wait := time.Duration((1 - lim.tokens) / lim.lim.Rate * float64(time.Second))
			return false, now.Add(wait + time.Millisecond)
		}
	}
	if acquire {
		if lim.lim.Rate > 0 {
			lim.tokens--
		}
		lim.running++
	}
	return true, time.Time{}
}

// limited reports whether name has a limit.
func (l *limiters) limited(name string) bool {
	if l == nil {
		return false
	}
	_, ok := l.m[name]
	return ok
}

// release ends an attempt of name started by check with acquire set.
func (l *limiters) release(name string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if lim := l.m[name]; lim != nil && lim.running > 0 {
		lim.running--
	}
}

// refund undoes a check with acquire set for an attempt that did not start.
func (l *limiters) refund(name string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if lim := l.m[name]; lim != nil {
		if lim.running > 0 {
			lim.running--
		}
		if lim.lim.Rate > 0 && lim.tokens+1 <= float64(lim.lim.Burst) {
			lim.tokens++
		}
	}
}

// endLimited releases the limit taken for an attempt of name and tells the
// scheduler, which may be holding jobs back for it.
func (d *Dispatcher) endLimited(name string) {
	if !d.limits.limited(name) {
		return
	}
	d.limits.release(name)
	select {
	case d.nudge <- struct{}{}:
	default:
	}
}

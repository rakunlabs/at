package nativeauth

import (
	"net/http"
	"net/netip"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/rakunlabs/at/internal/clientip"
)

const (
	loginSourceEvery = 6 * time.Second
	loginSourceBurst = 10
	loginSourceMax   = 4096
	loginSourceIdle  = 5 * time.Minute
)

// SourceLimiter gives every client address its own budget, so one caller
// cannot use up everybody's sign-in attempts. Concurrent hashing stays bounded
// by the password slots, and guessing by the per-account lockout.
type SourceLimiter struct {
	mu       sync.Mutex
	every    rate.Limit
	burst    int
	sources  map[string]*limitedSource
	overflow *rate.Limiter
}

type limitedSource struct {
	limit    *rate.Limiter
	lastSeen time.Time
}

func NewSourceLimiter(every rate.Limit, burst int) *SourceLimiter {
	return &SourceLimiter{every: every, burst: burst, sources: map[string]*limitedSource{}, overflow: rate.NewLimiter(every, burst)}
}

func newLoginLimiter() *SourceLimiter {
	return NewSourceLimiter(rate.Every(loginSourceEvery), loginSourceBurst)
}

func (l *SourceLimiter) allow(resolver clientip.Resolver, r *http.Request) bool {
	return l.allowKey(loginSourceKey(resolver.Addr(r)), time.Now())
}

// loginSourceKey groups IPv6 by /64: one subscriber controls a whole /64 and
// could otherwise use a new address for every attempt.
func loginSourceKey(addr netip.Addr) string {
	if addr.Is6() {
		if prefix, err := addr.Prefix(64); err == nil {
			return prefix.String()
		}
	}
	return addr.String()
}

func (l *SourceLimiter) allowKey(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	source, ok := l.sources[key]
	if !ok {
		if len(l.sources) >= loginSourceMax {
			for k, old := range l.sources {
				if now.Sub(old.lastSeen) >= loginSourceIdle {
					delete(l.sources, k)
				}
			}
		}
		// A full table makes new addresses share one budget instead of evicting
		// live ones, which would reset their limits.
		if len(l.sources) >= loginSourceMax {
			return l.overflow.AllowN(now, 1)
		}
		source = &limitedSource{limit: rate.NewLimiter(l.every, l.burst)}
		l.sources[key] = source
	}
	source.lastSeen = now
	return source.limit.AllowN(now, 1)
}

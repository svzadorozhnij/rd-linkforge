package rest

import (
	"math"
	"net/http"
	"net/netip"
	"strconv"
	"sync"
	"time"
)

const limitWindow = time.Minute

// limiter lets every key through at most max times a minute. All keys share one window,
// and their counts are thrown away together when it ends, so the memory stays bounded by
// the keys of one minute. It is safe for concurrent use.
type limiter struct {
	max int

	mu     sync.Mutex // guards the fields below
	ends   time.Time
	counts map[string]int
}

// allow counts one request of key. When it is one too many, allow returns how long to wait.
func (l *limiter) allow(key string, now time.Time) (wait time.Duration, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !now.Before(l.ends) {
		l.ends = now.Add(limitWindow)
		l.counts = make(map[string]int)
	}
	if l.counts[key] >= l.max {
		return l.ends.Sub(now), false
	}
	l.counts[key]++
	return 0, true
}

// within reports whether the request of key is inside the limit, and answers 429 itself
// when it is not. A nil limiter has no limit.
func (s *Server) within(l *limiter, w http.ResponseWriter, key string) bool {
	if l == nil {
		return true
	}
	wait, ok := l.allow(key, s.now())
	if !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
		writeError(w, http.StatusTooManyRequests, codeRateLimited, "too many requests, try again later")
	}
	return ok
}

// clientKey identifies a client by its address. One IPv6 client usually owns a whole /64,
// so all of it counts as one.
func clientKey(remoteAddr string) string {
	addrPort, err := netip.ParseAddrPort(remoteAddr)
	if err != nil {
		return remoteAddr
	}
	addr := addrPort.Addr().Unmap().WithZone("")
	if addr.Is4() {
		return addr.String()
	}
	prefix, err := addr.Prefix(64)
	if err != nil {
		return addr.String()
	}
	return prefix.String()
}

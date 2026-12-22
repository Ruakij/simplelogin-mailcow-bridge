package api

import (
	"context"
	"crypto/sha256"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	failureWindow = 5 * time.Minute
	// The limit per address is the lower one, so that a single address cannot
	// lock out an account.
	maxFailuresPerAddress = 10
	maxFailuresPerAccount = 20
	// maxTracked bounds the memory spent on addresses and accounts.
	maxTracked = 10000
	// evictionSample is how many entries are compared to make room for one.
	evictionSample = 16

	// MaxLoginWait is how long a login waits for pending ones to end.
	MaxLoginWait = 5 * time.Second
	// maxWaiting and maxWaitingPerKey bound the requests held back that way.
	maxWaiting       = 128
	maxWaitingPerKey = 32
	busyRetryAfter   = time.Second
)

type failures struct {
	count   int // failed logins until expires
	pending int // logins whose outcome is open
	waiting int // requests waiting for a pending login
	expires time.Time
	done    chan struct{} // closed when a pending login ends
}

func (f *failures) failed(now time.Time) int {
	if !now.Before(f.expires) {
		return 0
	}
	return f.count
}

type limit struct {
	key string
	max int
}

// limiter counts failed logins per key within a fixed window. A pending login
// may still fail, so failures and pending logins together never exceed a limit.
type limiter struct {
	mu       sync.Mutex
	entries  map[string]*failures
	waiting  int
	capacity int
	maxWait  time.Duration
	now      func() time.Time
}

func newLimiter() *limiter {
	return &limiter{entries: make(map[string]*failures), capacity: maxTracked, maxWait: MaxLoginWait, now: time.Now}
}

// reserve admits a login under every limit and returns done, which the caller
// runs with the outcome. While pending logins fill a limit, it waits for them.
//
// Without done the login is denied: blocked says that the failures alone reach
// a limit, otherwise too many logins are pending.
func (l *limiter) reserve(ctx context.Context, limits ...limit) (done func(failed bool), retryAfter time.Duration, blocked bool) {
	ctx, cancel := context.WithTimeout(ctx, l.maxWait)
	defer cancel()

	for {
		l.mu.Lock()
		now := l.now()
		var full *failures
		for _, lim := range limits {
			f := l.entries[lim.key]
			switch {
			case f == nil:
			case f.failed(now) >= lim.max:
				retryAfter = max(retryAfter, f.expires.Sub(now))
			case f.failed(now)+f.pending >= lim.max:
				full = f
			}
		}
		if retryAfter > 0 {
			l.mu.Unlock()
			return nil, retryAfter, true
		}
		if full == nil {
			done = l.admit(now, limits)
			l.mu.Unlock()
			if done == nil {
				return nil, busyRetryAfter, false
			}
			return done, 0, false
		}
		if l.waiting >= maxWaiting || full.waiting >= maxWaitingPerKey {
			l.mu.Unlock()
			return nil, busyRetryAfter, false
		}
		if full.done == nil {
			full.done = make(chan struct{})
		}
		changed := full.done
		full.waiting++
		l.waiting++
		l.mu.Unlock()

		select {
		case <-changed:
		case <-ctx.Done():
		}

		l.mu.Lock()
		full.waiting--
		l.waiting--
		l.mu.Unlock()
		if ctx.Err() != nil {
			return nil, busyRetryAfter, false
		}
	}
}

// admit marks a login as pending on every limit. It returns nil if there is no
// room to track it. The caller holds the lock.
func (l *limiter) admit(now time.Time, limits []limit) func(failed bool) {
	admitted := make(map[string]*failures, len(limits))
	finish := func(failed bool) {
		now := l.now()
		for key, f := range admitted {
			f.pending--
			if failed {
				if !now.Before(f.expires) {
					f.count, f.expires = 0, now.Add(failureWindow)
				}
				f.count++
			}
			if f.done != nil {
				close(f.done)
				f.done = nil
			}
			if f.count == 0 && f.pending == 0 && l.entries[key] == f {
				delete(l.entries, key)
			}
		}
	}

	for _, lim := range limits {
		f := l.entries[lim.key]
		if f == nil {
			if len(l.entries) >= l.capacity && !l.evict(now) {
				finish(false)
				return nil
			}
			f = &failures{}
			l.entries[lim.key] = f
		}
		f.pending++
		admitted[lim.key] = f
	}

	return func(failed bool) {
		l.mu.Lock()
		defer l.mu.Unlock()
		finish(failed)
	}
}

// evict removes an expired entry or, failing that, the one with the fewest
// failures among a random sample, so that blocked keys tend to survive a flood.
// Entries with pending logins stay, as dropping one would forget those.
func (l *limiter) evict(now time.Time) bool {
	victim, fewest, found, seen := "", 0, false, 0
	for key, f := range l.entries {
		if f.pending == 0 {
			if !now.Before(f.expires) {
				victim, found = key, true
				break
			}
			if !found || f.count < fewest {
				victim, fewest, found = key, f.count, true
			}
		}
		if seen++; seen == evictionSample {
			break
		}
	}
	if found {
		delete(l.entries, victim)
	}
	return found
}

func loginLimits(r *http.Request, trustedProxies []netip.Prefix, username string) []limit {
	// Hashed to give every account key the same size, whatever the client sends.
	account := sha256.Sum256([]byte(strings.ToLower(username)))
	return []limit{
		{key: "address:" + clientAddress(r, trustedProxies), max: maxFailuresPerAddress},
		{key: "account:" + string(account[:]), max: maxFailuresPerAccount},
	}
}

// untrustedForwarder reports a peer that sends X-Forwarded-For without being a
// trusted proxy.
func untrustedForwarder(r *http.Request, trustedProxies []netip.Prefix) bool {
	if r.Header.Get("X-Forwarded-For") == "" {
		return false
	}
	peer, err := netip.ParseAddrPort(r.RemoteAddr)
	return err == nil && !isTrusted(peer.Addr().Unmap().WithZone(""), trustedProxies)
}

func isTrusted(addr netip.Addr, trustedProxies []netip.Prefix) bool {
	return slices.ContainsFunc(trustedProxies, func(p netip.Prefix) bool { return p.Contains(addr) })
}

// parseForwarded reads an X-Forwarded-For entry. Some proxies add a port or put
// an IPv6 address in brackets.
func parseForwarded(entry string) (netip.Addr, error) {
	entry = strings.TrimSpace(entry)
	if withPort, err := netip.ParseAddrPort(entry); err == nil {
		return withPort.Addr(), nil
	}
	if inner, ok := strings.CutPrefix(entry, "["); ok {
		if inner, ok = strings.CutSuffix(inner, "]"); ok {
			entry = inner
		}
	}
	return netip.ParseAddr(entry)
}

// clientAddress is the peer of the connection. Behind a trusted proxy it is the
// right-most X-Forwarded-For entry that is not a trusted proxy itself, as the
// client controls everything left of it. IPv6 clients are grouped by /64, the
// usual size of one client's network.
func clientAddress(r *http.Request, trustedProxies []netip.Prefix) string {
	peer, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	addr := peer.Addr().Unmap().WithZone("")

	forwarded := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	for i := len(forwarded) - 1; i >= 0 && isTrusted(addr, trustedProxies); i-- {
		next, err := parseForwarded(forwarded[i])
		if err != nil {
			break
		}
		addr = next.Unmap().WithZone("")
	}

	if addr.Is6() {
		prefix, _ := addr.Prefix(64)
		return prefix.String()
	}
	return addr.String()
}

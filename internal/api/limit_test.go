package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"git.ruekov.eu/ruakij/simplelogin-mailcow-bridge/internal/auth"
	"git.ruekov.eu/ruakij/simplelogin-mailcow-bridge/internal/config"
)

// limitedAPI rejects every password but "pw". Its alias pattern is empty, so an
// accepted login ends in 500 without a mailcow.
func limitedAPI(cfg *config.Config) (*API, *atomic.Int64) {
	logins := &atomic.Int64{}
	return NewAPI(cfg, nil, authFunc(func(_, password string) error {
		logins.Add(1)
		if password != "pw" {
			return auth.RejectedError{Err: errors.New("bad password")}
		}
		return nil
	})), logins
}

const accepted = http.StatusInternalServerError

func expect(t *testing.T, w *httptest.ResponseRecorder, status int) {
	t.Helper()
	if w.Code != status {
		t.Fatalf("got %d %s, want %d", w.Code, w.Body, status)
	}
}

func TestLimitPerAddress(t *testing.T) {
	api, logins := limitedAPI(&config.Config{})
	now := time.Now()
	api.failedLogins.now = func() time.Time { return now }
	h := api.Router()

	for i := range maxFailuresPerAddress {
		expect(t, request(h, "192.0.2.1:1000", fmt.Sprintf("u%d@example.com:bad", i)), http.StatusUnauthorized)
	}
	w := request(h, "192.0.2.1:2000", "other@example.com:pw")
	expect(t, w, http.StatusTooManyRequests)
	if got := w.Header().Get("Retry-After"); got != strconv.Itoa(int(failureWindow.Seconds())) {
		t.Errorf("Retry-After %q", got)
	}
	if n := logins.Load(); n != maxFailuresPerAddress {
		t.Errorf("mail server saw %d logins", n)
	}
	// A forwarded header from an untrusted peer changes nothing.
	expect(t, request(h, "192.0.2.1:1000", "other@example.com:pw", "X-Forwarded-For", "198.51.100.9"), http.StatusTooManyRequests)
	expect(t, request(h, "192.0.2.2:1000", "other@example.com:pw"), accepted)

	now = now.Add(failureWindow)
	expect(t, request(h, "192.0.2.1:1000", "other@example.com:pw"), accepted)
}

func TestLimitPerAccount(t *testing.T) {
	api, _ := limitedAPI(&config.Config{})
	h := api.Router()

	for i := range maxFailuresPerAccount {
		expect(t, request(h, fmt.Sprintf("192.0.2.%d:1000", i+1), "U@example.com:bad"), http.StatusUnauthorized)
	}
	expect(t, request(h, "198.51.100.1:1000", "u@example.com:pw"), http.StatusTooManyRequests)
	expect(t, request(h, "198.51.100.1:1000", "other@example.com:pw"), accepted)
}

func TestOnlyRejectionsCount(t *testing.T) {
	api, _ := limitedAPI(&config.Config{})
	for range 3 * maxFailuresPerAccount {
		expect(t, request(api.Router(), "192.0.2.1:1000", "u@example.com:pw"), accepted)
	}
	down := NewAPI(&config.Config{}, nil, authFunc(func(_, _ string) error { return errors.New("down") }))
	for range 3 * maxFailuresPerAccount {
		expect(t, request(down.Router(), "192.0.2.1:1000", "u@example.com:pw"), http.StatusBadGateway)
	}
	if n := len(api.failedLogins.entries) + len(down.failedLogins.entries); n != 0 {
		t.Errorf("%d entries left", n)
	}
}

// parallelLogins sends n logins at once to an API whose mail server takes a
// moment, and returns the status codes and how many logins reached it.
func parallelLogins(t *testing.T, n int, verdict error) (codes map[int]int, logins int64) {
	t.Helper()
	var count atomic.Int64
	h := NewAPI(&config.Config{}, nil, authFunc(func(_, _ string) error {
		count.Add(1)
		time.Sleep(20 * time.Millisecond)
		return verdict
	})).Router()

	results := make(chan int, n)
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() { results <- request(h, "192.0.2.1:1000", "u@example.com:pw").Code })
	}
	wg.Wait()
	close(results)
	codes = map[int]int{}
	for code := range results {
		codes[code]++
	}
	return codes, count.Load()
}

func TestParallelGuessesStayWithinLimit(t *testing.T) {
	codes, logins := parallelLogins(t, 40, auth.RejectedError{Err: errors.New("bad password")})
	if logins != maxFailuresPerAddress || codes[http.StatusUnauthorized] != maxFailuresPerAddress ||
		codes[http.StatusTooManyRequests] != 40-maxFailuresPerAddress {
		t.Errorf("%d logins reached the mail server, answers %v", logins, codes)
	}
}

func TestParallelCorrectLoginsAllPass(t *testing.T) {
	if codes, _ := parallelLogins(t, 30, nil); codes[accepted] != 30 {
		t.Errorf("answers %v", codes)
	}
}

func TestWaitingForPendingLoginsIsBounded(t *testing.T) {
	l := newLimiter()
	l.maxWait = time.Minute
	lim := limit{key: "k", max: 1}
	pending, _, _ := l.reserve(t.Context(), lim)

	// waitFor blocks until n requests wait for the pending login.
	waitFor := func(n int) {
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
			l.mu.Lock()
			waiting := l.waiting
			l.mu.Unlock()
			if waiting == n {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%d requests wait, want %d", waiting, n)
			}
		}
	}
	denied := func(ctx context.Context) {
		done, retryAfter, blocked := l.reserve(ctx, lim)
		if done != nil || blocked || retryAfter != busyRetryAfter {
			t.Errorf("got %v %v %v", done != nil, retryAfter, blocked)
		}
	}

	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	for range maxWaitingPerKey {
		wg.Go(func() { denied(ctx) })
	}
	waitFor(maxWaitingPerKey)
	denied(t.Context()) // one too many, answered at once
	cancel()
	wg.Wait()
	waitFor(0)

	l.maxWait = 10 * time.Millisecond
	denied(t.Context())
	pending(false)
}

func TestTrackedKeysAreBounded(t *testing.T) {
	l := newLimiter()
	l.capacity = 32
	attempt := func(key string) bool {
		done, _, _ := l.reserve(t.Context(), limit{key: key, max: 5})
		if done != nil {
			done(true)
		}
		return done != nil
	}
	for range 5 {
		attempt("blocked")
	}
	pending, _, _ := l.reserve(t.Context(), limit{key: "pending", max: 5})
	for i := range 1000 {
		attempt(strconv.Itoa(i))
	}
	if len(l.entries) > l.capacity {
		t.Errorf("%d entries", len(l.entries))
	}
	if attempt("blocked") {
		t.Error("a flood of other keys lifted the block")
	}
	if l.entries["pending"] == nil {
		t.Error("an entry with a pending login was evicted")
	}
	pending(false)
}

func TestLimitBehindTrustedProxy(t *testing.T) {
	a, _ := limitedAPI(&config.Config{TrustedProxies: []netip.Prefix{netip.MustParsePrefix("10.0.0.1/32")}})
	h := a.Router()
	login := func(client, credentials string) *httptest.ResponseRecorder {
		return request(h, "10.0.0.1:1000", credentials, "X-Forwarded-For", client)
	}

	for range maxFailuresPerAddress {
		expect(t, login("198.51.100.1", "a@example.com:bad"), http.StatusUnauthorized)
	}
	expect(t, login("198.51.100.1", "b@example.com:pw"), http.StatusTooManyRequests)
	expect(t, login("198.51.100.2", "b@example.com:pw"), accepted)
}

// The logger holds on to the process stdout, so its output is read from a child.
func TestUntrustedForwardedHeaderWarnsOnce(t *testing.T) {
	const client = "203.0.113.77"
	if os.Getenv("LOG_CHILD") != "" {
		api, _ := limitedAPI(&config.Config{})
		for range 3 {
			request(api.Router(), "192.0.2.1:1000", "u@example.com:pw", "X-Forwarded-For", client)
		}
		return
	}

	child := exec.Command(os.Args[0], "-test.run=^TestUntrustedForwardedHeaderWarnsOnce$")
	child.Env = append(os.Environ(), "LOG_CHILD=1")
	out, err := child.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if n := strings.Count(string(out), "TRUSTED_PROXIES"); n != 1 {
		t.Errorf("warned %d times: %s", n, out)
	}
	if strings.Contains(string(out), client) {
		t.Error("the header value is logged")
	}
}

func TestClientAddress(t *testing.T) {
	trusted := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("fd00::1/128")}
	for _, tc := range []struct {
		remote, want string
		forwarded    []string
	}{
		{"192.0.2.1:1", "192.0.2.1", []string{"198.51.100.1"}},
		{"10.0.0.1:1", "10.0.0.1", nil},
		{"10.0.0.1:1", "198.51.100.1", []string{"203.0.113.7, 198.51.100.1"}},
		{"10.0.0.1:1", "198.51.100.1", []string{"203.0.113.7", "198.51.100.1, 10.0.0.2"}},
		{"10.0.0.1:1", "10.0.0.2", []string{"nonsense, 10.0.0.2"}},
		{"[::ffff:10.0.0.1]:1", "198.51.100.1", []string{"198.51.100.1"}},
		{"[fd00::1]:1", "2001:db8:1:2::/64", []string{"2001:db8:1:2:3:4:5:6"}},
		{"[2001:db8::1%eth0]:1", "2001:db8::/64", nil},
		{"10.0.0.1:1", "198.51.100.1", []string{"198.51.100.1:5555, 10.0.0.2:80"}},
		{"10.0.0.1:1", "2001:db8::/64", []string{"[2001:db8::7]:5555"}},
		{"10.0.0.1:1", "2001:db8::/64", []string{"[2001:db8::7]"}},
	} {
		r := httptest.NewRequest(http.MethodPost, "/", http.NoBody)
		r.RemoteAddr = tc.remote
		for _, v := range tc.forwarded {
			r.Header.Add("X-Forwarded-For", v)
		}
		if got := clientAddress(r, trusted); got != tc.want {
			t.Errorf("%s %q: got %s, want %s", tc.remote, tc.forwarded, got, tc.want)
		}
	}
}

// A client which disconnects gives up its waiting place, also with a request
// body the handler has no use for.
func TestDisconnectedClientStopsWaiting(t *testing.T) {
	release := make(chan struct{})
	a := NewAPI(&config.Config{}, nil, authFunc(func(_, _ string) error {
		<-release
		return auth.RejectedError{Err: errors.New("bad password")}
	}))
	a.failedLogins.maxWait = time.Minute
	server := httptest.NewServer(a.Router())
	defer server.Close()
	defer close(release)

	until := func(ok func(*limiter) bool, what string) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
			a.failedLogins.mu.Lock()
			done := ok(a.failedLogins)
			a.failedLogins.mu.Unlock()
			if done {
				return
			}
			if time.Now().After(deadline) {
				t.Fatal(what)
			}
		}
	}
	post := func(ctx context.Context) {
		r, _ := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/api/alias/random/new", strings.NewReader(`{"note":"x"}`))
		r.Header.Set("Authentication", "u@example.com:wrong")
		if response, err := server.Client().Do(r); err == nil {
			_ = response.Body.Close()
		}
	}

	// Logins pending up to the limit of the address make the next one wait.
	for range maxFailuresPerAddress {
		go post(t.Context())
	}
	until(func(l *limiter) bool {
		for _, entry := range l.entries {
			if entry.pending == maxFailuresPerAddress {
				return true
			}
		}
		return false
	}, "logins are not pending")

	ctx, cancel := context.WithCancel(t.Context())
	go post(ctx)
	until(func(l *limiter) bool { return l.waiting == 1 }, "request does not wait")
	cancel()
	until(func(l *limiter) bool { return l.waiting == 0 }, "disconnected client still waits")
}

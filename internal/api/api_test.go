package api

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"git.ruekov.eu/ruakij/simplelogin-mailcow-bridge/internal/auth"
	"git.ruekov.eu/ruakij/simplelogin-mailcow-bridge/internal/config"
)

type authFunc func(username, password string) error

func (f authFunc) Authenticate(username, password string) error { return f(username, password) }

func request(handler http.Handler, remoteAddr, credentials string, header ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/api/alias/random/new", strings.NewReader("{}"))
	r.RemoteAddr = remoteAddr
	r.Header.Set("Authentication", credentials)
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Add(header[i], header[i+1])
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	return w
}

func TestAuthenticationFailureStatus(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
		body   string
	}{
		{auth.RejectedError{Err: errors.New("bad password")}, http.StatusUnauthorized, "Authentication failed: bad password\n"},
		{fmt.Errorf("dial tcp 10.0.0.1:993: refused"), http.StatusBadGateway, "Authentication server unavailable\n"},
	} {
		handler := NewAPI(&config.Config{}, nil, authFunc(func(_, _ string) error { return tc.err })).Router()
		w := request(handler, "192.0.2.1:1000", "u@example.com:pw")
		if w.Code != tc.status || w.Body.String() != tc.body {
			t.Errorf("%v: got %d %q, want %d %q", tc.err, w.Code, w.Body, tc.status, tc.body)
		}
	}
}

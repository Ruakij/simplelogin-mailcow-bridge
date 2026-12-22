package mailcow

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// fakeMailcow answers the connectivity check and hands alias requests to add.
func fakeMailcow(t *testing.T, add http.HandlerFunc) *MailcowClient {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/get/mailq/all", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "[]")
	})
	mux.HandleFunc("/", add)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	client, err := NewMailcowClient(server.URL, "key")
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestCreateAliasResult(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		ok         bool
	}{
		{"success list", `[{"type":"success","msg":["alias_added","a@example.com"]}]`, true},
		{"success object", `{"type":"success","msg":"alias_added"}`, true},
		{"danger", `[{"type":"danger","msg":["is_alias_or_mailbox","a@example.com"]}]`, false},
		{"error object", `{"type":"error","msg":"Cannot add item"}`, false},
		{"mixed", `[{"type":"success"},{"type":"danger"}]`, false},
		{"empty list", `[]`, false},
		{"empty object", `{}`, false},
		{"empty body", ``, false},
		{"html", `<html>login</html>`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := fakeMailcow(t, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, tc.body) })
			err := client.CreateAlias("a@example.com", "u@example.com", false, false, "")
			if (err == nil) != tc.ok {
				t.Errorf("body %q: error %v, want success %v", tc.body, err, tc.ok)
			}
		})
	}
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	var reached atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached.Add(1)
		fmt.Fprint(w, `{"type":"success"}`)
	}))
	defer target.Close()
	redirect := func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+r.URL.Path, http.StatusMovedPermanently)
	}

	client := fakeMailcow(t, redirect)
	if err := client.CreateAlias("a@example.com", "u@example.com", false, false, ""); err == nil {
		t.Error("redirected alias request counted as success")
	}

	server := httptest.NewServer(http.HandlerFunc(redirect))
	defer server.Close()
	if _, err := NewMailcowClient(server.URL, "key"); err == nil {
		t.Error("redirected connectivity check succeeded")
	}
	if n := reached.Load(); n != 0 {
		t.Errorf("redirect target got %d requests", n)
	}
}

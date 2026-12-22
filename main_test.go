package main

import (
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"git.ruekov.eu/ruakij/simplelogin-mailcow-bridge/internal/api"
	"git.ruekov.eu/ruakij/simplelogin-mailcow-bridge/internal/auth"
	"git.ruekov.eu/ruakij/simplelogin-mailcow-bridge/internal/mailcow"
)

// A request cut off by WriteTimeout can leave behind an alias that the client
// never learns of. IMAP and SMTP share the two mail server limits.
func TestWriteTimeoutCoversEveryDeadline(t *testing.T) {
	worst := api.MaxLoginWait + auth.DialTimeout + auth.DialogueTimeout + mailcow.RequestTimeout
	if limit := newServer("", nil).WriteTimeout; worst >= limit {
		t.Errorf("a request can take %s, WriteTimeout is %s", worst, limit)
	}
}

func TestServerDropsSlowHeader(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := newServer("", http.NotFoundHandler())
	go func() { _ = server.Serve(listener) }()
	defer server.Close()

	conn, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := io.WriteString(conn, "POST / HTTP/1.1\r\nHost: x\r\n"); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	if _, err := io.ReadAll(conn); err != nil {
		t.Errorf("connection still open: %v", err)
	}
}

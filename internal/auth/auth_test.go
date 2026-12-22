package auth

import (
	"bufio"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// fakeMailServer runs serve for every TLS connection and returns a module that
// trusts its certificate.
func fakeMailServer(t *testing.T, method string, serve func(net.Conn)) *AuthModule {
	t.Helper()
	certs := httptest.NewTLSServer(nil)
	t.Cleanup(certs.Close)

	listener, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: certs.TLS.Certificates})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				serve(conn)
			}()
		}
	}()

	module, err := NewAuthModule(method, listener.Addr().String(), 0)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(certs.Certificate())
	module.tlsConfig = &tls.Config{RootCAs: roots}
	return module
}

func TestSilentServerTimesOut(t *testing.T) {
	for _, method := range []string{"IMAP", "SMTP"} {
		t.Run(method, func(t *testing.T) {
			module := fakeMailServer(t, method, func(c net.Conn) { _, _ = io.Copy(io.Discard, c) })
			module.timeout = 200 * time.Millisecond

			done := make(chan error, 1)
			go func() { done <- module.Authenticate("u@example.com", "pw") }()
			select {
			case err := <-done:
				if err == nil {
					t.Error("authenticated against a silent server")
				}
			case <-time.After(5 * time.Second):
				t.Error("still blocked")
			}
		})
	}
}

// fakeIMAP answers AUTHENTICATE with reply, or hangs up if reply is empty.
func fakeIMAP(reply string) func(net.Conn) {
	return func(c net.Conn) {
		fmt.Fprint(c, "* OK [CAPABILITY IMAP4rev1 AUTH=PLAIN] ready\r\n")
		lines := bufio.NewScanner(c)
		for lines.Scan() {
			tag, command, _ := strings.Cut(lines.Text(), " ")
			if !strings.HasPrefix(command, "AUTHENTICATE ") {
				fmt.Fprintf(c, "* BYE\r\n%s OK done\r\n", tag)
				continue
			}
			fmt.Fprint(c, "+ \r\n")
			if !lines.Scan() || reply == "" {
				return
			}
			fmt.Fprintf(c, "%s %s\r\n", tag, reply)
		}
	}
}

// fakeSMTP answers AUTH with reply.
func fakeSMTP(reply string) func(net.Conn) {
	return func(c net.Conn) {
		fmt.Fprint(c, "220 ready\r\n")
		lines := bufio.NewScanner(c)
		for lines.Scan() {
			switch verb, _, _ := strings.Cut(lines.Text(), " "); verb {
			case "EHLO":
				fmt.Fprint(c, "250-fake\r\n250 AUTH PLAIN\r\n")
			case "AUTH":
				fmt.Fprintf(c, "%s\r\n", reply)
			default:
				fmt.Fprint(c, "221 bye\r\n")
			}
		}
	}
}

// refuseHello answers EHLO and HELO with reply.
func refuseHello(reply string) func(net.Conn) {
	return func(c net.Conn) {
		fmt.Fprint(c, "220 ready\r\n")
		lines := bufio.NewScanner(c)
		for lines.Scan() {
			fmt.Fprintf(c, "%s\r\n", reply)
		}
	}
}

func TestVerdictOnCredentials(t *testing.T) {
	const ok, rejected, unavailable = "ok", "rejected", "unavailable"
	for _, tc := range []struct {
		name, method string
		serve        func(net.Conn)
		want         string
	}{
		{"imap ok", "IMAP", fakeIMAP("OK done"), ok},
		{"imap no", "IMAP", fakeIMAP("NO [AUTHENTICATIONFAILED] failed"), rejected},
		{"imap unavailable", "IMAP", fakeIMAP("NO [UNAVAILABLE] backend down"), unavailable},
		{"imap authorization failed", "IMAP", fakeIMAP("NO [AUTHORIZATIONFAILED] failed"), rejected},
		{"imap no without code", "IMAP", fakeIMAP("NO failed"), rejected},
		{"imap limit", "IMAP", fakeIMAP("NO [LIMIT] too many connections"), unavailable},
		{"imap server bug", "IMAP", fakeIMAP("NO [SERVERBUG] oops"), unavailable},
		{"imap in use", "IMAP", fakeIMAP("NO [INUSE] mailbox locked"), unavailable},
		{"imap bad", "IMAP", fakeIMAP("BAD unknown command"), unavailable},
		{"imap hangup", "IMAP", fakeIMAP(""), unavailable},
		{"smtp ok", "SMTP", fakeSMTP("235 ok"), ok},
		{"smtp bad credentials", "SMTP", fakeSMTP("535 failed"), rejected},
		{"smtp temporary", "SMTP", fakeSMTP("454 try later"), unavailable},
		{"smtp bad sequence", "SMTP", fakeSMTP("503 AUTH not allowed"), unavailable},
		{"smtp mechanism", "SMTP", fakeSMTP("504 unrecognized type"), unavailable},
		{"smtp encryption", "SMTP", fakeSMTP("538 encryption required"), unavailable},
		{"smtp hello refused", "SMTP", refuseHello("550 go away"), unavailable},
		{"smtp hello 535", "SMTP", refuseHello("535 go away"), unavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := fakeMailServer(t, tc.method, tc.serve).Authenticate("u@example.com", "pw")
			got := ok
			if _, is := errors.AsType[RejectedError](err); is {
				got = rejected
			} else if err != nil {
				got = unavailable
			}
			if got != tc.want {
				t.Errorf("got %s (%v), want %s", got, err, tc.want)
			}
		})
	}
}

package auth

import (
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http/httptest"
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

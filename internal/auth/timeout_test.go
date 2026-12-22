package auth

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"
)

// silentAt greets and answers every command up to the named one, which it and
// everything after it leaves unanswered.
func silentAt(greeting, command string) func(net.Conn) {
	return func(c net.Conn) {
		fmt.Fprintf(c, "%s\r\n", greeting)
		lines := bufio.NewScanner(c)
		for lines.Scan() {
			if strings.Contains(lines.Text(), command) {
				break
			}
			tag, _, _ := strings.Cut(lines.Text(), " ")
			switch {
			case strings.HasPrefix(lines.Text(), "EHLO"):
				fmt.Fprint(c, "250-fake\r\n250 AUTH PLAIN\r\n")
			default:
				fmt.Fprintf(c, "%s OK done\r\n", tag)
			}
		}
		for lines.Scan() {
		}
	}
}

func TestServerSilentAfterGreetingTimesOut(t *testing.T) {
	const greeting = "* OK [CAPABILITY IMAP4rev1 AUTH=PLAIN SASL-IR] ready"
	for _, tc := range []struct{ name, method, greeting, command string }{
		{"imap capability", "IMAP", "* OK ready", "CAPABILITY"},
		{"imap login", "IMAP", greeting, "AUTHENTICATE"},
		{"imap logout", "IMAP", greeting, "LOGOUT"},
		{"smtp auth", "SMTP", "220 ready", "AUTH "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			module := fakeMailServer(t, tc.method, silentAt(tc.greeting, tc.command))
			module.timeout = 200 * time.Millisecond

			done := make(chan error, 1)
			go func() { done <- module.Authenticate("u@example.com", "pw") }()
			select {
			case err := <-done:
				if _, rejected := errors.AsType[RejectedError](err); rejected {
					t.Errorf("timeout counts as a failed login: %v", err)
				}
				// A server silent at LOGOUT has accepted the login.
				if (err == nil) != (tc.command == "LOGOUT") {
					t.Errorf("got %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Error("still blocked")
			}
		})
	}
}

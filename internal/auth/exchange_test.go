package auth

import (
	"bufio"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"runtime"
	"strings"
	"testing"
	"time"
)

// longCredentials are what LOGIN would send as a literal.
var longCredentials = []struct{ name, username, password string }{
	{"non-ascii password", "u@example.com", "pässword"},
	{"non-ascii username", "ü@example.com", "pw"},
	{"9000 byte password", "u@example.com", strings.Repeat("p", 9000)},
}

func greeting(saslIR bool) string {
	if saslIR {
		return "* OK [CAPABILITY IMAP4rev1 AUTH=PLAIN SASL-IR] ready\r\n"
	}
	return "* OK [CAPABILITY IMAP4rev1 AUTH=PLAIN] ready\r\n"
}

// noLibraryGoroutines fails if the mail library keeps a goroutine running.
func noLibraryGoroutines(t *testing.T) {
	t.Helper()
	stacks := make([]byte, 1<<20)
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		running := string(stacks[:runtime.Stack(stacks, true)])
		if !strings.Contains(running, "emersion/go-imap") {
			return
		}
		if time.Now().After(deadline) {
			t.Errorf("goroutine left behind:\n%s", running)
			return
		}
	}
}

func authenticateWithin(t *testing.T, module *AuthModule, username, password string) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- module.Authenticate(username, password) }()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("still blocked")
		return nil
	}
}

// Silence, a hangup, BYE and unasked continuation requests in place of each
// answer of the SASL exchange give no verdict and leave nothing running.
func TestBrokenSASLExchange(t *testing.T) {
	answers := []struct{ name, send string }{
		{"silent", ""},
		{"hangup", ""},
		{"bye", "* BYE shutting down\r\n"},
		{"continuation", "+ \r\n"},
		{"challenge", "+ Zm9v\r\n"},
	}
	for _, saslIR := range []bool{true, false} {
		// Step 0 answers the command, step 1 the response sent after "+".
		steps := 2
		if saslIR {
			steps = 1
		}
		for step := range steps {
			for _, answer := range answers {
				// An empty continuation request is what step 0 asks for without SASL-IR.
				if answer.name == "continuation" && step == 0 && !saslIR {
					continue
				}
				for _, credentials := range longCredentials {
					name := fmt.Sprintf("sasl-ir=%v/step %d/%s/%s", saslIR, step, answer.name, credentials.name)
					t.Run(name, func(t *testing.T) {
						module := fakeMailServer(t, "IMAP", func(c net.Conn) {
							fmt.Fprint(c, greeting(saslIR))
							lines := bufio.NewReader(c)
							_, _ = lines.ReadString('\n')
							if step == 1 {
								fmt.Fprint(c, "+ \r\n")
								_, _ = lines.ReadString('\n')
							}
							if answer.name == "hangup" {
								return
							}
							fmt.Fprint(c, answer.send)
							for {
								if _, err := lines.ReadString('\n'); err != nil {
									return
								}
							}
						})
						module.timeout = 200 * time.Millisecond

						err := authenticateWithin(t, module, credentials.username, credentials.password)
						if _, rejected := errors.AsType[RejectedError](err); err == nil || rejected {
							t.Errorf("got %v", err)
						}
						noLibraryGoroutines(t)
					})
				}
			}
		}
	}
}

func TestIMAPCredentialsArriveUnchanged(t *testing.T) {
	for _, saslIR := range []bool{true, false} {
		for _, credentials := range longCredentials {
			t.Run(fmt.Sprintf("sasl-ir=%v/%s", saslIR, credentials.name), func(t *testing.T) {
				module := fakeMailServer(t, "IMAP", func(c net.Conn) {
					fmt.Fprint(c, greeting(saslIR))
					lines := bufio.NewScanner(c)
					for lines.Scan() {
						fields := strings.Fields(lines.Text())
						if fields[1] != "AUTHENTICATE" {
							fmt.Fprintf(c, "* BYE\r\n%s OK done\r\n", fields[0])
							continue
						}
						var response string
						switch {
						case saslIR && len(fields) == 4:
							response = fields[3]
						case !saslIR && len(fields) == 3:
							fmt.Fprint(c, "+ \r\n")
							lines.Scan()
							response = lines.Text()
						}
						sent, _ := base64.StdEncoding.DecodeString(response)
						verdict := "NO wrong"
						if string(sent) == "\x00"+credentials.username+"\x00"+credentials.password {
							verdict = "OK done"
						}
						fmt.Fprintf(c, "%s %s\r\n", fields[0], verdict)
					}
				})

				if err := authenticateWithin(t, module, credentials.username, credentials.password); err != nil {
					t.Error(err)
				}
				noLibraryGoroutines(t)
			})
		}
	}
}

func TestIMAPServerWithoutAuthPlain(t *testing.T) {
	sent := make(chan string, 1)
	module := fakeMailServer(t, "IMAP", func(c net.Conn) {
		fmt.Fprint(c, "* OK [CAPABILITY IMAP4rev1 AUTH=LOGIN] ready\r\n")
		line, _ := bufio.NewReader(c).ReadString('\n')
		sent <- line
	})

	err := authenticateWithin(t, module, "u@example.com", "pw")
	if _, rejected := errors.AsType[RejectedError](err); err == nil || rejected || !strings.Contains(err.Error(), "AUTH=PLAIN") {
		t.Errorf("got %v", err)
	}
	if line := <-sent; line != "" {
		t.Errorf("sent %q", line)
	}
}

// A library waiting for something a closed connection does not end must not
// keep the caller.
func TestConverseReturnsWithoutTheDialogue(t *testing.T) {
	module := fakeMailServer(t, "IMAP", func(c net.Conn) { _, _ = io.Copy(io.Discard, c) })
	module.timeout = 50 * time.Millisecond
	conn, err := module.dial()
	if err != nil {
		t.Fatal(err)
	}

	stuck := make(chan struct{})
	defer close(stuck)
	start := time.Now()
	err = module.converse(conn, func() error { <-stuck; return nil })
	if !errors.Is(err, errNoAnswer) || time.Since(start) > 5*time.Second {
		t.Errorf("got %v after %s", err, time.Since(start))
	}
}

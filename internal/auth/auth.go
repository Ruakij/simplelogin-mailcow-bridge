package auth

import (
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/smtp"
	"net/textproto"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"git.ruekov.eu/ruakij/simplelogin-mailcow-bridge/internal/logger"
	"github.com/emersion/go-imap"
	"github.com/emersion/go-imap/client"
	"github.com/emersion/go-imap/commands"
	"github.com/emersion/go-imap/responses"
	"github.com/emersion/go-sasl"
)

const (
	// DialTimeout limits connecting to the mail server, TLS handshake included.
	DialTimeout = 10 * time.Second
	// DialogueTimeout limits everything after that. Mail servers delay logins from
	// an address with recent failures, Dovecot by more than 15 seconds.
	DialogueTimeout = 30 * time.Second
)

// RejectedError reports that the mail server refused the credentials. Every other
// authentication error means that the server gave no verdict on them.
type RejectedError struct{ Err error }

func (e RejectedError) Error() string { return e.Err.Error() }

func (e RejectedError) Unwrap() error { return e.Err }

// serverFaults are the codes of a tagged NO which leave the credentials unjudged.
var serverFaults = []imap.StatusRespCode{"UNAVAILABLE", "LIMIT", "SERVERBUG", "INUSE"}

// AuthModule is a module for authenticating users against Mailcow
type AuthModule struct {
	method        string
	serverAddress string
	cacheTTL      time.Duration
	cache         map[string]time.Time
	cacheMutex    sync.RWMutex
	logger        *logger.Logger
	timeout       time.Duration
	tlsConfig     *tls.Config // nil verifies against the system roots
}

// NewAuthModule creates a new AuthModule
func NewAuthModule(method, serverAddress string, cacheTTL int) (*AuthModule, error) {
	if method == "" || serverAddress == "" {
		return nil, fmt.Errorf("method and serverAddress must be set")
	}

	return &AuthModule{
		method:        method,
		serverAddress: serverAddress,
		cacheTTL:      time.Duration(cacheTTL) * time.Second,
		cache:         make(map[string]time.Time),
		logger:        logger.WithComponent("Auth"),
		timeout:       DialogueTimeout,
	}, nil
}

// IsCacheEnabled returns true if caching is enabled (TTL > 0)
func (a *AuthModule) IsCacheEnabled() bool {
	return a.cacheTTL > 0
}

// hashCredentials creates a secure hash for the credential cache
func hashCredentials(username, password string) string {
	hash := sha256.Sum256([]byte(username + ":" + password))
	return fmt.Sprintf("%x", hash)
}

// Authenticate authenticates a user against Mailcow
func (a *AuthModule) Authenticate(username, password string) error {
	requestID := fmt.Sprintf("AUTH-%d", time.Now().UnixNano())
	log := a.logger.WithRequestID(requestID)

	maskedUser := logger.Mask(username, 0.25)

	if a.IsCacheEnabled() {
		credHash := hashCredentials(username, password)
		a.cacheMutex.RLock()
		expiry, found := a.cache[credHash]
		a.cacheMutex.RUnlock()

		if found && time.Now().Before(expiry) {
			log.Debug("Using cached authentication for user %s (valid until %s)",
				maskedUser, expiry.Format(time.RFC3339))
			return nil
		}

		if found {
			log.Debug("Cached authentication for user %s has expired, re-authenticating", maskedUser)
		}
	}

	log.Info("Starting %s authentication for user %s to server %s",
		strings.ToUpper(a.method), maskedUser, a.serverAddress)

	var err error
	startTime := time.Now()

	switch strings.ToUpper(a.method) {
	case "IMAP":
		err = a.authenticateIMAP(username, password, requestID)
	case "SMTP":
		err = a.authenticateSMTP(username, password, requestID)
	default:
		err = fmt.Errorf("unsupported authentication method: %s", a.method)
		log.Error("%v", err)
		return err
	}

	duration := time.Since(startTime)
	if err != nil {
		log.Error("Authentication failed after %s: %v", logger.FormatDuration(duration), err)
		return err
	}

	if a.IsCacheEnabled() {
		credHash := hashCredentials(username, password)
		expiry := time.Now().Add(a.cacheTTL)

		a.cacheMutex.Lock()
		a.cache[credHash] = expiry
		a.cacheMutex.Unlock()

		log.Debug("Cached authentication for user %s (valid until %s)",
			maskedUser, expiry.Format(time.RFC3339))
	}

	log.Info("Authentication successful for user %s (took %s)", maskedUser, logger.FormatDuration(duration))
	return nil
}

// CleanupCache removes expired entries from the cache
func (a *AuthModule) CleanupCache() int {
	if !a.IsCacheEnabled() {
		return 0
	}

	now := time.Now()
	removed := 0

	a.cacheMutex.Lock()
	defer a.cacheMutex.Unlock()

	for key, expiry := range a.cache {
		if now.After(expiry) {
			delete(a.cache, key)
			removed++
		}
	}

	if removed > 0 {
		a.logger.Debug("Cleaned up %d expired cache entries", removed)
	}

	return removed
}

// CacheStats returns statistics about the cache
func (a *AuthModule) CacheStats() (int, int) {
	if !a.IsCacheEnabled() {
		return 0, 0
	}

	now := time.Now()
	total := 0
	valid := 0

	a.cacheMutex.RLock()
	defer a.cacheMutex.RUnlock()

	for _, expiry := range a.cache {
		total++
		if now.Before(expiry) {
			valid++
		}
	}

	return total, valid
}

// authenticateIMAP authenticates a user against the IMAP server
func (a *AuthModule) authenticateIMAP(username, password, requestID string) error {
	log := a.logger.WithRequestID(requestID)
	log.Debug("Establishing TLS connection to IMAP server")

	conn, err := a.dial()
	if err != nil {
		log.Error("Failed to connect to IMAP server: %v", err)
		return fmt.Errorf("failed to connect to IMAP server: %w", err)
	}
	log.Debug("TLS connection established")

	// A server which accepts the login and leaves LOGOUT unanswered has given
	// its verdict.
	var accepted atomic.Bool
	err = a.converse(conn, func() error {
		return imapDialogue(conn, username, password, &accepted, log)
	})
	if errors.Is(err, errNoAnswer) && accepted.Load() {
		return nil
	}
	return err
}

// imapDialogue logs in with AUTHENTICATE PLAIN, which sends the credentials as
// base64. LOGIN sends some of them as a literal, and go-imap waits for the
// server to ask for it even after the connection is gone.
func imapDialogue(conn net.Conn, username, password string, accepted *atomic.Bool, log *logger.Logger) error {
	c, err := client.New(conn)
	if err != nil {
		log.Error("Failed to create IMAP client: %v", err)
		return fmt.Errorf("failed to create IMAP client: %w", err)
	}

	offered, err := c.SupportAuth(sasl.Plain)
	if err != nil {
		log.Error("Failed to read IMAP capabilities: %v", err)
		return fmt.Errorf("failed to read IMAP capabilities: %w", err)
	}
	if !offered {
		err = errors.New("IMAP server does not offer AUTH=PLAIN")
		log.Error("%v, which the login requires", err)
		return err
	}
	saslIR, err := c.Support("SASL-IR")
	if err != nil {
		log.Error("Failed to read IMAP capabilities: %v", err)
		return fmt.Errorf("failed to read IMAP capabilities: %w", err)
	}

	mechanism := sasl.NewPlainClient("", username, password)
	_, initialResponse, err := mechanism.Start()
	if err != nil {
		return fmt.Errorf("IMAP authentication failed: %w", err)
	}
	command := &commands.Authenticate{Mechanism: sasl.Plain}
	exchange := &responses.Authenticate{Mechanism: mechanism, RepliesCh: make(chan []byte, 10)}
	// The response goes on the command line only if the server allows that,
	// otherwise it follows the server's continuation request.
	if saslIR {
		command.InitialResponse = initialResponse
	} else {
		exchange.InitialResponse = initialResponse
	}

	// Client.Authenticate does not tell a refusal from a lost connection, the
	// status does.
	status, err := c.Execute(command, exchange)
	if err == nil {
		err = status.Err()
	}
	if err != nil {
		log.Error("IMAP login failed: %v", err)
		err = fmt.Errorf("IMAP authentication failed: %w", err)
		if status != nil && status.Type == imap.StatusRespNo && !slices.Contains(serverFaults, status.Code) {
			return RejectedError{err}
		}
		return err
	}
	accepted.Store(true)
	log.Debug("IMAP login successful")

	if err := c.Logout(); err != nil {
		log.Error("IMAP logout error: %v", err)
		return fmt.Errorf("IMAP logout error: %w", err)
	}

	return nil
}

func (a *AuthModule) authenticateSMTP(username, password, requestID string) error {
	log := a.logger.WithRequestID(requestID)
	log.Debug("Preparing SMTP authentication")

	host, _, err := net.SplitHostPort(a.serverAddress)
	if err != nil {
		log.Error("Invalid server address format: %v", err)
		return fmt.Errorf("invalid server address format: %w", err)
	}

	auth := smtp.PlainAuth("", username, password, host)

	conn, err := a.dial()
	if err != nil {
		log.Error("Failed to connect to SMTP server: %v", err)
		return fmt.Errorf("failed to connect to SMTP server: %w", err)
	}
	return a.converse(conn, func() error {
		return smtpDialogue(conn, host, auth, log)
	})
}

func smtpDialogue(conn net.Conn, host string, auth smtp.Auth, log *logger.Logger) error {
	c, err := smtp.NewClient(conn, host)
	if err != nil {
		log.Error("Failed to create SMTP client: %v", err)
		return fmt.Errorf("failed to create SMTP client: %w", err)
	}
	defer c.Close()

	// Auth would greet the server itself and return a refused greeting as if it
	// answered the credentials.
	if err := c.Hello("localhost"); err != nil {
		log.Error("SMTP greeting failed: %v", err)
		return fmt.Errorf("SMTP greeting failed: %w", err)
	}

	if err := c.Auth(auth); err != nil {
		log.Error("SMTP authentication failed: %v", err)
		var reply *textproto.Error
		rejected := errors.As(err, &reply) && reply.Code == 535
		err = fmt.Errorf("SMTP authentication failed: %w", err)
		if rejected {
			return RejectedError{err}
		}
		return err
	}
	log.Debug("SMTP authentication successful")

	return nil
}

var errNoAnswer = errors.New("no answer from the mail server")

// dial connects to the mail server.
func (a *AuthModule) dial() (*tls.Conn, error) {
	return tls.DialWithDialer(&net.Dialer{Timeout: DialTimeout}, "tcp", a.serverAddress, a.tlsConfig)
}

// converse runs dialogue on the connection and closes it. It returns at the
// dialogue timeout even if dialogue does not: closing the connection ends the
// reads and writes of a mail library, but not necessarily every wait in it.
func (a *AuthModule) converse(conn *tls.Conn, dialogue func() error) error {
	result := make(chan error, 1)
	go func() {
		defer conn.Close()
		result <- dialogue()
	}()

	timeout := time.NewTimer(a.timeout)
	defer timeout.Stop()
	select {
	case err := <-result:
		return err
	case <-timeout.C:
		// Closing the TLS connection sends an alert, which can block.
		_ = conn.NetConn().Close()
		return fmt.Errorf("%w within %s", errNoAnswer, a.timeout)
	}
}

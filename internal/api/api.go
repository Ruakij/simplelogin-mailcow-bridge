package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/mux"

	"git.ruekov.eu/ruakij/simplelogin-mailcow-bridge/internal/alias"
	"git.ruekov.eu/ruakij/simplelogin-mailcow-bridge/internal/auth"
	"git.ruekov.eu/ruakij/simplelogin-mailcow-bridge/internal/config"
	"git.ruekov.eu/ruakij/simplelogin-mailcow-bridge/internal/logger"
	"git.ruekov.eu/ruakij/simplelogin-mailcow-bridge/internal/mailcow"
)

// maxBodySize is far above what a client sends along with an alias request.
const maxBodySize = 64 << 10

type authenticator interface {
	Authenticate(username, password string) error
}

// API is the API handler
type API struct {
	config        *config.Config
	mailcowClient *mailcow.MailcowClient
	authModule    authenticator
	router        *mux.Router
	failedLogins  *limiter
	// forwardedWarning limits the hint about TRUSTED_PROXIES to one per process.
	forwardedWarning sync.Once
	logger           *logger.Logger
}

// NewAPI creates a new API handler
func NewAPI(cfg *config.Config, mailcowClient *mailcow.MailcowClient, authModule authenticator) *API {
	api := &API{
		config:        cfg,
		mailcowClient: mailcowClient,
		authModule:    authModule,
		router:        mux.NewRouter(),
		failedLogins:  newLimiter(),
		logger:        logger.WithComponent("API"),
	}

	if cfg.CORSAllowOrigin != "" {
		api.router.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Access-Control-Allow-Origin", cfg.CORSAllowOrigin)
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
				w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authentication")
				if r.Method == http.MethodOptions {
					w.WriteHeader(http.StatusOK)
					return
				}
				next.ServeHTTP(w, r)
			})
		})
	}

	api.routes()
	return api
}

// Router returns the router
func (a *API) Router() http.Handler {
	return a.router
}

func (a *API) routes() {
	a.router.PathPrefix("/").Methods("OPTIONS").HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	a.router.HandleFunc("/api/alias/random/new", a.handleNewAlias).Methods("POST")
	a.logger.Debug("Registered route: POST /api/alias/random/new")
}

// authenticate runs a login and reports to done whether it failed.
func (a *API) authenticate(done func(failed bool), username, password string) (err error) {
	rejected := false
	defer func() { done(rejected) }()

	err = a.authModule.Authenticate(username, password)
	_, rejected = errors.AsType[auth.RejectedError](err)
	return err
}

func (a *API) handleNewAlias(w http.ResponseWriter, r *http.Request) {
	requestID := fmt.Sprintf("%d", time.Now().UnixNano())
	log := a.logger.WithRequestID(requestID)

	log.Info("Processing new alias request")

	// Get username and password from the Authentication header
	// Format: "Authentication: username:password"
	authHeader := r.Header.Get("Authentication")
	if authHeader == "" {
		log.Warn("Authentication failed: No Authentication header provided")
		http.Error(w, "Unauthorized: Authentication header required", http.StatusUnauthorized)
		return
	}

	// Split the header value to get username and password
	credentials := strings.SplitN(authHeader, ":", 2)
	if len(credentials) != 2 {
		log.Warn("Authentication failed: Invalid Authentication header format")
		http.Error(w, "Unauthorized: Authentication header must be in the format 'username:password'", http.StatusUnauthorized)
		return
	}

	username := credentials[0]
	password := credentials[1]

	// Mask username for logging
	maskedUser := logger.Mask(username, 0.25)
	log.Info("Authenticating user: %s", maskedUser)

	if untrustedForwarder(r, a.config.TrustedProxies) {
		a.forwardedWarning.Do(func() {
			log.Warn("Ignoring X-Forwarded-For from untrusted peer %s. Behind a reverse proxy all clients share one failed login limit unless TRUSTED_PROXIES names it", r.RemoteAddr)
		})
	}

	// The server notices a client going away, which gives up its waiting place,
	// only once the body is read. The content is of no use here.
	_, _ = io.Copy(io.Discard, http.MaxBytesReader(w, r.Body, maxBodySize))

	done, retryAfter, blocked := a.failedLogins.reserve(r.Context(), loginLimits(r, a.config.TrustedProxies, username)...)
	if done == nil {
		reason := "Too many login attempts in progress"
		if blocked {
			reason = "Too many failed logins"
		}
		log.Warn("%s for user %s or client address of %s", reason, maskedUser, r.RemoteAddr)
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(retryAfter.Seconds()))))
		http.Error(w, reason+", try again later", http.StatusTooManyRequests)
		return
	}

	// Authenticate user against Mailcow
	if err := a.authenticate(done, username, password); err != nil {
		if _, rejected := errors.AsType[auth.RejectedError](err); !rejected {
			// The error names the mail server address, so it stays in the log.
			log.Error("Authentication unavailable: %v", err)
			http.Error(w, "Authentication server unavailable", http.StatusBadGateway)
			return
		}
		errorMsg := fmt.Sprintf("Authentication failed: %v", err)
		log.Warn("%s", errorMsg)
		http.Error(w, errorMsg, http.StatusUnauthorized)
		return
	}
	log.Info("User %s authenticated successfully", maskedUser)

	// Generate alias
	log.Info("Generating alias using pattern: %s", a.config.AliasGenerationPattern)
	generatedAlias, err := alias.GenerateAlias(username, a.config.AliasGenerationPattern)
	if err != nil {
		errorMsg := fmt.Sprintf("Failed to generate alias: %v", err)
		log.Error("%s", errorMsg)
		http.Error(w, errorMsg, http.StatusInternalServerError)
		return
	}
	maskedGeneratedAlias := logger.Mask(generatedAlias, 0.25)
	log.Info("Generated alias: %s", maskedGeneratedAlias)

	// Create alias in Mailcow
	log.Info("Creating alias in Mailcow: %s -> %s", maskedGeneratedAlias, maskedUser)
	if err := a.mailcowClient.CreateAlias(generatedAlias, username, a.config.MailcowAliasSOGoVisible, a.config.MailcowAliasAllowSendAs, a.config.MailcowAliasPublicComment); err != nil {
		errorMsg := fmt.Sprintf("Failed to create alias in Mailcow: %v", err)
		log.Error("%s", errorMsg)
		http.Error(w, errorMsg, http.StatusInternalServerError)
		return
	}

	log.Info("Alias created successfully in Mailcow")

	type aliasResponse struct {
		Alias          string `json:"alias"`
		ExpirationDate string `json:"expiration_date"`
	}
	response := aliasResponse{
		Alias:          generatedAlias,
		ExpirationDate: time.Now().AddDate(10, 0, 0).Format(time.RFC3339), // Fixed +10 years expiration for simplicity, we cannot use temp aliases in Mailcow via external Api
	}

	// Return response as JSON
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(response); err != nil {
		log.Error("Failed to encode response: %v", err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	log.Info("Successfully completed new alias request")
}

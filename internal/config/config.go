package config

import (
	"errors"
	"fmt"
	"math"
	"net"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"

	"git.ruekov.eu/ruakij/simplelogin-mailcow-bridge/internal/alias"
)

// Config stores the application configuration
type Config struct {
	Port                      int
	MailcowAdminAPIURL        string
	MailcowAdminAPIKey        string
	MailcowAuthMethod         string
	MailcowServerAddress      string
	MailcowAliasSOGoVisible   bool
	MailcowAliasAllowSendAs   bool
	MailcowAliasPublicComment string
	AliasGenerationPattern    string
	// Auth caching configuration
	AuthCacheTTL int // in seconds, 0 means disabled
	// CORS configuration
	CORSAllowOrigin string
	// Proxies whose X-Forwarded-For names the client, for the failed login limit
	TrustedProxies []netip.Prefix
	// Logging configuration
	LogLevel    string
	LogColorize bool
}

// LoadConfig loads the configuration from environment variables
func LoadConfig() (*Config, error) {
	if err := checkRequiredEnvKeys(
		"MAILCOW_ADMIN_API_URL",
		"MAILCOW_ADMIN_API_KEY",
		"MAILCOW_SERVER_ADDRESS",
	); err != nil {
		return nil, err
	}

	var invalid []error
	check := func(key string, err error) {
		if err != nil {
			invalid = append(invalid, fmt.Errorf("invalid %s: %w", key, err))
		}
	}
	intSetting := func(key string, defaultValue, minValue, maxValue int) int {
		value, err := getEnvInt(key, defaultValue, minValue, maxValue)
		check(key, err)
		return value
	}
	boolSetting := func(key string, defaultValue bool) bool {
		value, err := getEnvBool(key, defaultValue)
		check(key, err)
		return value
	}

	trustedProxies, err := parsePrefixes(os.Getenv("TRUSTED_PROXIES"))
	check("TRUSTED_PROXIES", err)

	cfg := &Config{
		TrustedProxies:            trustedProxies,
		Port:                      intSetting("PORT", 8080, 1, 65535),
		MailcowAdminAPIURL:        getEnvString("MAILCOW_ADMIN_API_URL", ""),
		MailcowAdminAPIKey:        getEnvString("MAILCOW_ADMIN_API_KEY", ""),
		MailcowAuthMethod:         getEnvString("MAILCOW_AUTH_METHOD", "IMAP"),
		MailcowServerAddress:      getEnvString("MAILCOW_SERVER_ADDRESS", ""),
		MailcowAliasSOGoVisible:   boolSetting("MAILCOW_ALIAS_SOGO_VISIBLE", false),
		MailcowAliasAllowSendAs:   boolSetting("MAILCOW_ALIAS_ALLOW_SEND_AS", false),
		MailcowAliasPublicComment: getEnvString("MAILCOW_ALIAS_PUBLIC_COMMENT", "simplelogin-mailcow-bridge"),
		AliasGenerationPattern:    getEnvString("ALIAS_GENERATION_PATTERN", "{firstname}.{lastname}@%d"),
		AuthCacheTTL:              intSetting("AUTH_CACHE_TTL", 300, math.MinInt32, math.MaxInt32),
		LogLevel:                  getEnvString("LOG_LEVEL", "INFO"),
		LogColorize:               boolSetting("LOG_COLOR", true),
		CORSAllowOrigin:           getEnvString("CORS_ALLOW_ORIGIN", ""),
	}

	if method := strings.ToUpper(cfg.MailcowAuthMethod); method != "IMAP" && method != "SMTP" {
		check("MAILCOW_AUTH_METHOD", fmt.Errorf("%q is neither IMAP nor SMTP", cfg.MailcowAuthMethod))
	}
	if level := strings.ToUpper(cfg.LogLevel); !slices.Contains([]string{"DEBUG", "INFO", "WARN", "WARNING", "ERROR"}, level) {
		check("LOG_LEVEL", fmt.Errorf("%q is not one of DEBUG, INFO, WARN, ERROR", cfg.LogLevel))
	}
	if host, port, err := net.SplitHostPort(cfg.MailcowServerAddress); err != nil || host == "" || port == "" {
		check("MAILCOW_SERVER_ADDRESS", fmt.Errorf("%q is not in the form host:port", cfg.MailcowServerAddress))
	}
	// A broken pattern would otherwise fail every request.
	_, err = alias.GenerateAlias("user@example.com", cfg.AliasGenerationPattern)
	check("ALIAS_GENERATION_PATTERN", err)

	if len(invalid) > 0 {
		return nil, errors.Join(invalid...)
	}
	return cfg, nil
}

// Helper functions
func getEnvString(key, defaultValue string) string {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return defaultValue
	}

	return value
}

func getEnvInt(key string, defaultValue, minValue, maxValue int) (int, error) {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return defaultValue, nil
	}

	parsed, err := strconv.Atoi(value)
	if err != nil || parsed < minValue || parsed > maxValue {
		return 0, fmt.Errorf("%q is not a whole number from %d to %d", value, minValue, maxValue)
	}

	return parsed, nil
}

func getEnvBool(key string, defaultValue bool) (bool, error) {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return defaultValue, nil
	}

	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return false, fmt.Errorf("%q is neither true nor false", value)
	}

	return parsed, nil
}

// parsePrefixes reads a comma separated list of IP addresses and CIDR ranges.
func parsePrefixes(list string) ([]netip.Prefix, error) {
	var prefixes []netip.Prefix
	for entry := range strings.SplitSeq(list, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if addr, err := netip.ParseAddr(entry); err == nil {
			// Peers are compared unmapped, so IPv4 entries have to be as well.
			addr = addr.Unmap()
			prefixes = append(prefixes, netip.PrefixFrom(addr, addr.BitLen()))
			continue
		}
		prefix, err := netip.ParsePrefix(entry)
		if err != nil {
			return nil, fmt.Errorf("%q is neither an IP address nor a CIDR range", entry)
		}
		if addr := prefix.Addr(); addr.Is4In6() {
			bits := prefix.Bits() - 96
			if bits < 0 {
				return nil, fmt.Errorf("%q mixes IPv4-mapped and other IPv6 addresses", entry)
			}
			prefix = netip.PrefixFrom(addr.Unmap(), bits)
		}
		prefixes = append(prefixes, prefix)
	}
	return prefixes, nil
}

func checkRequiredEnvKeys(keys ...string) error {
	missingKeys := make([]string, 0)

	for _, key := range keys {
		if strings.TrimSpace(os.Getenv(key)) == "" {
			missingKeys = append(missingKeys, key)
		}
	}

	if len(missingKeys) > 0 {
		return fmt.Errorf("required environment variables not set: %s", strings.Join(missingKeys, ", "))
	}

	return nil
}

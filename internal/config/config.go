package config

import (
	"fmt"
	"net/netip"
	"os"
	"strconv"
	"strings"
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

	trustedProxies, err := parsePrefixes(os.Getenv("TRUSTED_PROXIES"))
	if err != nil {
		return nil, fmt.Errorf("invalid TRUSTED_PROXIES: %w", err)
	}

	cfg := &Config{
		TrustedProxies:            trustedProxies,
		Port:                      getEnvInt("PORT", 8080),
		MailcowAdminAPIURL:        getEnvString("MAILCOW_ADMIN_API_URL", ""),
		MailcowAdminAPIKey:        getEnvString("MAILCOW_ADMIN_API_KEY", ""),
		MailcowAuthMethod:         getEnvString("MAILCOW_AUTH_METHOD", "IMAP"),
		MailcowServerAddress:      getEnvString("MAILCOW_SERVER_ADDRESS", ""),
		MailcowAliasSOGoVisible:   getEnvBool("MAILCOW_ALIAS_SOGO_VISIBLE", false),
		MailcowAliasAllowSendAs:   getEnvBool("MAILCOW_ALIAS_ALLOW_SEND_AS", false),
		MailcowAliasPublicComment: getEnvString("MAILCOW_ALIAS_PUBLIC_COMMENT", "simplelogin-mailcow-bridge"),
		AliasGenerationPattern:    getEnvString("ALIAS_GENERATION_PATTERN", "{firstname}.{lastname}@%d"),
		AuthCacheTTL:              getEnvInt("AUTH_CACHE_TTL", 300),
		LogLevel:                  getEnvString("LOG_LEVEL", "INFO"),
		LogColorize:               getEnvBool("LOG_COLOR", true),
		CORSAllowOrigin:           getEnvString("CORS_ALLOW_ORIGIN", ""),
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

func getEnvInt(key string, defaultValue int) int {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return defaultValue
	}

	parsed, err := strconv.Atoi(value)
	if err != nil {
		return defaultValue
	}

	return parsed
}

func getEnvBool(key string, defaultValue bool) bool {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return defaultValue
	}

	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return defaultValue
	}

	return parsed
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

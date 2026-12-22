package config

import (
	"strings"
	"testing"
)

func setRequired(t *testing.T) {
	t.Helper()
	t.Setenv("MAILCOW_ADMIN_API_URL", "https://mail.example.com")
	t.Setenv("MAILCOW_ADMIN_API_KEY", "key")
	t.Setenv("MAILCOW_SERVER_ADDRESS", "mail.example.com:993")
}

func TestTrustedProxies(t *testing.T) {
	setRequired(t)

	cfg, err := LoadConfig()
	if err != nil || len(cfg.TrustedProxies) != 0 {
		t.Fatalf("default: %v %v", cfg, err)
	}

	t.Setenv("TRUSTED_PROXIES", "10.0.0.1, 172.16.0.0/12,::1")
	cfg, err = LoadConfig()
	if err != nil || len(cfg.TrustedProxies) != 3 || cfg.TrustedProxies[0].String() != "10.0.0.1/32" {
		t.Fatalf("list: %v %v", cfg, err)
	}

	t.Setenv("TRUSTED_PROXIES", "::ffff:10.0.0.1,::ffff:172.16.0.0/108")
	cfg, err = LoadConfig()
	if err != nil || len(cfg.TrustedProxies) != 2 || cfg.TrustedProxies[0].String() != "10.0.0.1/32" ||
		cfg.TrustedProxies[1].String() != "172.16.0.0/12" {
		t.Fatalf("mapped: %v %v", cfg, err)
	}

	t.Setenv("TRUSTED_PROXIES", "::ffff:0:0/80")
	if _, err := LoadConfig(); err == nil {
		t.Fatal("mapped prefix wider than IPv4 accepted")
	}

	t.Setenv("TRUSTED_PROXIES", "proxy.local")
	if _, err := LoadConfig(); err == nil || !strings.Contains(err.Error(), "TRUSTED_PROXIES") {
		t.Fatalf("host name: %v", err)
	}
}

package main

import (
	"strings"
	"testing"

	"gamma-iaas/internal/mcp"
)

// envMap превращает map в функцию getenv.
func envMap(m map[string]string) func(string) string {
	return func(key string) string { return m[key] }
}

func TestParseConfigFromEnv(t *testing.T) {
	env := envMap(map[string]string{
		"GAMMA_BASE_URL": "http://portal.example:8080",
		"GAMMA_SESSION":  "sess-1",
		"GAMMA_USER":     "dev-billing",
		"GAMMA_PASSWORD": "demo",
	})
	cfg, err := parseConfig(nil, env)
	if err != nil {
		t.Fatalf("parseConfig: %v", err)
	}
	if cfg.HTTPAddr != "" {
		t.Errorf("HTTPAddr = %q, want пусто (stdio-режим по умолчанию)", cfg.HTTPAddr)
	}
	if cfg.Client.BaseURL != "http://portal.example:8080" {
		t.Errorf("BaseURL = %q", cfg.Client.BaseURL)
	}
	if cfg.Client.Session != "sess-1" || cfg.Client.User != "dev-billing" || cfg.Client.Password != "demo" {
		t.Errorf("Client = %+v", cfg.Client)
	}
}

func TestParseConfigFlagsOverrideEnv(t *testing.T) {
	env := envMap(map[string]string{
		"GAMMA_BASE_URL": "http://portal.example:8080",
		"GAMMA_USER":     "dev-billing",
		"GAMMA_PASSWORD": "demo",
	})
	cfg, err := parseConfig([]string{"--http", ":8090", "--base-url", "http://127.0.0.1:9999"}, env)
	if err != nil {
		t.Fatalf("parseConfig: %v", err)
	}
	if cfg.HTTPAddr != ":8090" {
		t.Errorf("HTTPAddr = %q, want :8090", cfg.HTTPAddr)
	}
	if cfg.Client.BaseURL != "http://127.0.0.1:9999" {
		t.Errorf("BaseURL = %q, want значение из --base-url", cfg.Client.BaseURL)
	}
	// Учётные данные по-прежнему из env.
	if cfg.Client.User != "dev-billing" || cfg.Client.Password != "demo" {
		t.Errorf("Client = %+v", cfg.Client)
	}
}

func TestParseConfigEmptyEnv(t *testing.T) {
	cfg, err := parseConfig(nil, envMap(nil))
	if err != nil {
		t.Fatalf("parseConfig: %v", err)
	}
	if cfg.HTTPAddr != "" {
		t.Errorf("HTTPAddr = %q, want пусто", cfg.HTTPAddr)
	}
	if cfg.Client.BaseURL != "" || cfg.Client.Session != "" || cfg.Client.User != "" || cfg.Client.Password != "" {
		t.Errorf("Client = %+v, want пустые значения (дефолты применит mcp.NewPortalClient)", cfg.Client)
	}
	// Клиент с такими настройками создаётся без ошибки (BASE_URL по умолчанию),
	// но без сессии — методы вернут ErrNoSession.
	pc, err := mcp.NewPortalClient(cfg.Client)
	if err != nil {
		t.Fatalf("NewPortalClient(пустой конфиг): %v", err)
	}
	if pc == nil {
		t.Fatal("NewPortalClient вернул nil")
	}
}

func TestParseConfigTrimAndEmptyHTTP(t *testing.T) {
	env := envMap(map[string]string{
		"GAMMA_BASE_URL": "  http://portal.example:8080  ",
		"GAMMA_SESSION":  " sess-1 ",
		"GAMMA_USER":     " dev-billing ",
		"GAMMA_PASSWORD": "demo",
	})
	// --http="" явно → stdio-режим; --base-url с пробелами.
	cfg, err := parseConfig([]string{"--http=", "--base-url", "  http://other:9090  "}, env)
	if err != nil {
		t.Fatalf("parseConfig: %v", err)
	}
	if cfg.HTTPAddr != "" {
		t.Errorf("HTTPAddr = %q, want пусто", cfg.HTTPAddr)
	}
	if cfg.Client.BaseURL != "http://other:9090" {
		t.Errorf("BaseURL = %q, want trimmed", cfg.Client.BaseURL)
	}
	if cfg.Client.Session != "sess-1" || cfg.Client.User != "dev-billing" {
		t.Errorf("Session/User = %q/%q, want trimmed", cfg.Client.Session, cfg.Client.User)
	}
}

func TestParseConfigInvalidFlag(t *testing.T) {
	_, err := parseConfig([]string{"--no-such-flag"}, envMap(nil))
	if err == nil {
		t.Fatal("parseConfig с неизвестным флагом: want error")
	}
	if !strings.Contains(err.Error(), "no-such-flag") {
		t.Errorf("err = %v, want упоминание флага", err)
	}
}

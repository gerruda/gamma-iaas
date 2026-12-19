// Package config загружает конфигурацию портала из переменных окружения.
package config

import (
	"os"
	"strings"
)

// Config — конфигурация запуска портала.
type Config struct {
	// Mode: "memory" (тесты/демо без внешних сервисов) или "prod" (реальные PG/etcd/Redis/Ansible).
	Mode string

	HTTPAddr string
	GRPCAddr string

	// Реальный стек (используется в Mode=prod).
	DatabaseURL   string
	EtcdEndpoints []string
	RedisAddr     string

	// LLM-ассистент.
	LLMProvider string // "stub" | "qwen"
	QwenBaseURL string
	QwenAPIKey  string
	QwenModel   string

	// Ansible playbook для шага bootstrap.
	AnsiblePlaybook string

	// AutoSeed — засеивать демо-данные при старте (memory-режим).
	AutoSeed bool
}

// Load читает конфигурацию из окружения с разумными дефолтами.
func Load() Config {
	return Config{
		Mode:            getenv("APP_MODE", "memory"),
		HTTPAddr:        getenv("HTTP_ADDR", ":8080"),
		GRPCAddr:        getenv("GRPC_ADDR", ":50051"),
		DatabaseURL:     os.Getenv("DATABASE_URL"),
		EtcdEndpoints:   splitNonEmpty(os.Getenv("ETCD_ENDPOINTS")),
		RedisAddr:       os.Getenv("REDIS_ADDR"),
		LLMProvider:     getenv("LLM_PROVIDER", "stub"),
		QwenBaseURL:     getenv("QWEN_BASE_URL", "https://dashscope.aliyuncs.com/compatible-mode/v1"),
		QwenAPIKey:      os.Getenv("QWEN_API_KEY"),
		QwenModel:       getenv("QWEN_MODEL", "qwen-flash"),
		AnsiblePlaybook: getenv("ANSIBLE_PLAYBOOK", "ansible/bootstrap.yml"),
		AutoSeed:        getenvBool("AUTO_SEED", true),
	}
}

func getenv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func getenvBool(key string, def bool) bool {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return def
	}
}

func splitNonEmpty(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

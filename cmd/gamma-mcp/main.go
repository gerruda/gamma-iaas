// Команда gamma-mcp — MCP-сервер портала Gamma-IaaS.
//
// Тонкий MCP-слой поверх REST API портала: tools и resources вызывают HTTP API
// (тем самым действуют RBAC, квоты и валидация настроек портала). Поддерживает
// два транспорта:
//   - stdio (по умолчанию): для Claude Desktop / Cursor и других MCP-клиентов;
//     stdout занят JSON-RPC протоколом, поэтому все логи идут только в stderr;
//   - Streamable HTTP: флаг --http :8090 → endpoint http://host:8090/mcp.
//
// Конфигурация из окружения: GAMMA_BASE_URL, GAMMA_SESSION (готовая cookie
// gamma_session) либо пара GAMMA_USER/GAMMA_PASSWORD (вход через /api/login).
package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/mark3labs/mcp-go/server"

	"gamma-iaas/internal/mcp"
)

// cliConfig — разобранная конфигурация запуска: транспорт и параметры клиента.
type cliConfig struct {
	// HTTPAddr — адрес Streamable HTTP (например, ":8090"); пусто — stdio.
	HTTPAddr string
	// Client — конфигурация клиента портала.
	Client mcp.Config
}

// parseConfig разбирает флаги и переменные окружения.
//   - --http: адрес Streamable HTTP; пусто (по умолчанию) — stdio-режим;
//   - --base-url: переопределяет GAMMA_BASE_URL;
//   - GAMMA_SESSION / GAMMA_USER / GAMMA_PASSWORD: авторизация в портале.
func parseConfig(args []string, getenv func(string) string) (cliConfig, error) {
	fs := flag.NewFlagSet("gamma-mcp", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	httpAddr := fs.String("http", "", "адрес Streamable HTTP (например, :8090); пусто — stdio-режим")
	baseURL := fs.String("base-url", getenv("GAMMA_BASE_URL"), "базовый URL портала Gamma-IaaS (переопределяет GAMMA_BASE_URL)")
	if err := fs.Parse(args); err != nil {
		return cliConfig{}, err
	}
	cfg := cliConfig{
		HTTPAddr: strings.TrimSpace(*httpAddr),
		Client: mcp.Config{
			BaseURL:  strings.TrimSpace(*baseURL),
			Session:  strings.TrimSpace(getenv("GAMMA_SESSION")),
			User:     strings.TrimSpace(getenv("GAMMA_USER")),
			Password: getenv("GAMMA_PASSWORD"),
		},
	}
	return cfg, nil
}

// serveHTTP запускает Streamable HTTP MCP-сервер: endpoint /mcp, корень "/" —
// служебная информация. WriteTimeout не задаём: транспорт может держать
// долгоживущие потоки. По SIGINT/SIGTERM выполняется graceful shutdown.
func serveHTTP(addr string, srv *server.MCPServer) error {
	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           mcp.NewHTTPHandler(srv),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	display := addr
	if strings.HasPrefix(addr, ":") {
		display = "127.0.0.1" + addr
	}
	log.Printf("gamma-mcp: Streamable HTTP MCP на %s (endpoint http://%s/mcp)", addr, display)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	errCh := make(chan error, 1)
	go func() { errCh <- httpSrv.ListenAndServe() }()
	select {
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := httpSrv.Shutdown(shutdownCtx); err != nil {
			return err
		}
		return nil
	}
}

func main() {
	// В stdio-режиме stdout — канал JSON-RPC протокола; любые логи только в stderr.
	log.SetOutput(os.Stderr)
	log.SetFlags(log.LstdFlags)

	cfg, err := parseConfig(os.Args[1:], os.Getenv)
	if err != nil {
		log.Fatalf("gamma-mcp: разбор аргументов: %v", err)
	}
	pc, err := mcp.NewPortalClient(cfg.Client)
	if err != nil {
		log.Fatalf("gamma-mcp: инициализация клиента портала: %v", err)
	}
	if cfg.Client.Session == "" && (cfg.Client.User == "" || cfg.Client.Password == "") {
		log.Printf("gamma-mcp: внимание: не заданы GAMMA_SESSION или GAMMA_USER/GAMMA_PASSWORD — вызовы портала будут возвращать ошибку «нет сессии»")
	}
	srv := mcp.NewServer(pc)

	if cfg.HTTPAddr != "" {
		if err := serveHTTP(cfg.HTTPAddr, srv); err != nil {
			log.Fatalf("gamma-mcp: HTTP-сервер: %v", err)
		}
		return
	}
	log.Printf("gamma-mcp: stdio-режим (MCP JSON-RPC через stdin/stdout, логи — в stderr)")
	if err := server.ServeStdio(srv); err != nil {
		log.Fatalf("gamma-mcp: stdio: %v", err)
	}
}

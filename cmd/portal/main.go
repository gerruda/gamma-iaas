// Команда portal — точка входа демо-портала Gamma-IaaS.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"gamma-iaas/internal/agent"
	"gamma-iaas/internal/ansible"
	"gamma-iaas/internal/config"
	"gamma-iaas/internal/domain"
	"gamma-iaas/internal/etcdx"
	"gamma-iaas/internal/llm"
	"gamma-iaas/internal/server"
	"gamma-iaas/internal/store"
	"gamma-iaas/internal/workflow"
)

// portFallbackAttempts — сколько портов подряд пробовать, если выбранный занят.
const portFallbackAttempts = 20

func main() {
	httpFlag := flag.String("http", "", "HTTP-адрес (хост:порт); по умолчанию HTTP_ADDR или :8080")
	grpcFlag := flag.String("grpc", "", "gRPC-адрес (хост:порт); по умолчанию GRPC_ADDR или :50051")
	strictPorts := flag.Bool("strict-ports", false, "не подбирать другой порт, если выбранный занят (завершиться с ошибкой)")
	flag.Parse()

	cfg := config.Load()
	if *httpFlag != "" {
		cfg.HTTPAddr = *httpFlag
	}
	if *grpcFlag != "" {
		cfg.GRPCAddr = *grpcFlag
	}

	st, err := buildStore(cfg)
	if err != nil {
		log.Fatalf("init store: %v", err)
	}
	defer st.Close()

	conf, err := buildConfig(cfg)
	if err != nil {
		log.Fatalf("init config store: %v", err)
	}
	defer conf.Close()

	engine := buildEngine(st, cfg)
	go reconcileLoop(engine)

	ai := buildAgent(st, engine, cfg)

	srv := server.New(server.Options{
		Store:  st,
		Config: conf,
		Engine: engine,
		AIChat: func(ctx context.Context, user domain.User, ms []domain.Membership, groupID, message string) (server.AIChatResult, error) {
			res, herr := ai.Handle(ctx, user, ms, groupID, message)
			if herr != nil {
				return server.AIChatResult{}, herr
			}
			return server.AIChatResult{Reply: res.Reply, Action: res.Intent.Action, Operation: res.Operation}, nil
		},
	})

	attempts := portFallbackAttempts
	if *strictPorts {
		attempts = 1
	}

	// gRPC-сервер: занимаем порт (при занятости — следующий свободный).
	grpcLis, grpcAddr, err := listenWithFallback(cfg.GRPCAddr, attempts)
	if err != nil {
		log.Fatalf("не удалось занять gRPC-адрес %s: %v\nУкажите другой: --grpc :50052 (или GRPC_ADDR=:50052)", cfg.GRPCAddr, err)
	}
	defer grpcLis.Close()
	grpcSrv := srv.NewGRPCServer()
	go func() {
		if err := grpcSrv.Serve(grpcLis); err != nil {
			log.Fatalf("grpc server: %v", err)
		}
	}()

	// HTTP-сервер.
	httpLis, httpAddr, err := listenWithFallback(cfg.HTTPAddr, attempts)
	if err != nil {
		log.Fatalf("не удалось занять HTTP-адрес %s: %v\nУкажите другой: --http :8081 (или HTTP_ADDR=:8081)", cfg.HTTPAddr, err)
	}
	defer httpLis.Close()

	httpSrv := &http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		// WriteTimeout не задаём: SSE-watch etcd — долгоживущий поток.
	}

	printStartupBanner(cfg.Mode, httpAddr, grpcAddr)

	if err := httpSrv.Serve(httpLis); err != nil {
		log.Fatalf("http server: %v", err)
	}
}

// listenWithFallback занимает addr; если порт занят и attempts > 1 — пробует
// следующие порты подряд (port+1, port+2, ...). Возвращает listener и
// фактический адрес host:port (с реальным портом, включая случай :0).
func listenWithFallback(addr string, attempts int) (net.Listener, string, error) {
	if attempts < 1 {
		attempts = 1
	}
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, "", fmt.Errorf("некорректный адрес %q: %w", addr, err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 0 || port > 65535 {
		return nil, "", fmt.Errorf("некорректный порт в адресе %q", addr)
	}
	for i := 0; i < attempts; i++ {
		tryPort := port + i
		if tryPort > 65535 {
			break
		}
		lis, lerr := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(tryPort)))
		if lerr == nil {
			actualPort := tryPort
			if tryPort == 0 {
				if tcp, ok := lis.Addr().(*net.TCPAddr); ok {
					actualPort = tcp.Port
				}
			}
			actual := net.JoinHostPort(host, strconv.Itoa(actualPort))
			if i > 0 {
				log.Printf("адрес %s занят — использую %s", addr, actual)
			}
			return lis, actual, nil
		}
		if !isAddrInUse(lerr) {
			return nil, "", lerr
		}
		// занят — пробуем следующий порт
	}
	return nil, "", fmt.Errorf("порты %d..%d заняты (попробовано %d)", port, port+attempts-1, attempts)
}

// isAddrInUse сообщает, что ошибка bind связана с занятым адресом.
func isAddrInUse(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, syscall.EADDRINUSE) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "address already in use") || strings.Contains(msg, "only one usage of each socket address")
}

// printStartupBanner печатает адреса, по которым можно подключиться.
func printStartupBanner(mode, httpAddr, grpcAddr string) {
	log.Printf("Gamma-IaaS demo portal запущен (mode=%s)", mode)
	log.Printf("  HTTP : %s", strings.Join(accessURLs("http", httpAddr), "  "))
	log.Printf("  gRPC : %s", strings.Join(accessTargets(grpcAddr), "  "))
	log.Printf("  вход : откройте HTTP-адрес → «Быстрый вход» (демо-аккаунты, пароль demo)")
}

// accessURLs — список URL для подключения по адресу привязки (scheme://host:port).
func accessURLs(scheme, addr string) []string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return []string{scheme + "://" + addr}
	}
	hosts := accessHosts(host)
	out := make([]string, 0, len(hosts))
	for _, h := range hosts {
		out = append(out, scheme+"://"+net.JoinHostPort(h, port))
	}
	return out
}

// accessTargets — список host:port для подключения (gRPC).
func accessTargets(addr string) []string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return []string{addr}
	}
	hosts := accessHosts(host)
	out := make([]string, 0, len(hosts))
	for _, h := range hosts {
		out = append(out, net.JoinHostPort(h, port))
	}
	return out
}

// accessHosts: если привязка на все интерфейсы ("" / 0.0.0.0 / ::) — отдаём
// localhost + все локальные IPv4; иначе — указанный хост.
func accessHosts(bindHost string) []string {
	if bindHost != "" && bindHost != "0.0.0.0" && bindHost != "::" {
		return []string{bindHost}
	}
	hosts := []string{"127.0.0.1"}
	hosts = append(hosts, localIPv4s()...)
	return hosts
}

// localIPv4s возвращает локальные не-loopback IPv4-адреса (для лога адресов).
func localIPv4s() []string {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, a := range addrs {
		ipnet, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip := ipnet.IP.To4()
		if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
			continue
		}
		s := ip.String()
		if seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

func buildStore(cfg config.Config) (store.Store, error) {
	switch cfg.Mode {
	case "prod":
		return nil, fmt.Errorf("prod mode is not implemented yet: run with APP_MODE=memory")
	default:
		mem := store.NewMemory()
		if cfg.AutoSeed {
			if err := store.SeedDemo(mem); err != nil {
				return nil, fmt.Errorf("seed demo data: %w", err)
			}
		}
		return mem, nil
	}
}

func buildConfig(cfg config.Config) (etcdx.ConfigStore, error) {
	switch cfg.Mode {
	case "prod":
		return nil, fmt.Errorf("prod etcd client is not implemented yet: run with APP_MODE=memory")
	default:
		return etcdx.NewMemory(), nil
	}
}

// buildEngine собирает workflow-движок. Если ansible-playbook доступен в PATH,
// шаг bootstrap реальный; иначе — встроенная симуляция.
func buildEngine(st store.Store, cfg config.Config) *workflow.Engine {
	var ar workflow.AnsibleRunner
	if ansible.Available() {
		ar = ansible.New(cfg.AnsiblePlaybook)
		log.Printf("ansible-playbook найден: шаг bootstrap будет реальным")
	} else {
		log.Printf("ansible-playbook не найден: шаг bootstrap симулируется")
	}
	return workflow.New(workflow.Options{
		Store:      st,
		Ansible:    ar,
		StuckAfter: 5 * time.Minute,
		RunTimeout: 2 * time.Minute,
	})
}

// buildAgent собирает ИИ-помощника. Основной LLM — из конфига (stub/qwen),
// fallback — StubLLM (на случай ошибки Qwen).
func buildAgent(st store.Store, engine workflow.Runner, cfg config.Config) *agent.Agent {
	primary, err := llm.New(llm.Config{
		Provider: cfg.LLMProvider,
		BaseURL:  cfg.QwenBaseURL,
		APIKey:   cfg.QwenAPIKey,
		Model:    cfg.QwenModel,
	})
	if err != nil {
		log.Printf("LLM %q недоступен (%v) — использую StubLLM", cfg.LLMProvider, err)
		primary = llm.NewStub()
	}
	log.Printf("ИИ-помощник: основной LLM=%s, fallback=stub", primary.Name())
	return agent.New(agent.Options{
		Store:       st,
		Engine:      engine,
		LLM:         primary,
		Fallback:    llm.NewStub(),
		WaitTimeout: 10 * time.Second,
	})
}

// reconcileLoop периодически помечает зависшие в provisioning операции как error.
func reconcileLoop(engine *workflow.Engine) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for range ticker.C {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		res, err := engine.Reconcile(ctx)
		cancel()
		if err != nil {
			log.Printf("reconcile: %v", err)
		} else if len(res) > 0 {
			log.Printf("reconcile: обработано операций: %d", len(res))
		}
	}
}

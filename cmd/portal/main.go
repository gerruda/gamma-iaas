// Команда portal — точка входа демо-портала Gamma-IaaS.
package main

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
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

func main() {
	cfg := config.Load()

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

	// gRPC-сервер (порт GRPC_ADDR, reflection включён).
	lis, err := net.Listen("tcp", cfg.GRPCAddr)
	if err != nil {
		log.Fatalf("listen grpc %s: %v", cfg.GRPCAddr, err)
	}
	grpcSrv := srv.NewGRPCServer()
	go func() {
		log.Printf("gRPC listening on %s", cfg.GRPCAddr)
		if err := grpcSrv.Serve(lis); err != nil {
			log.Fatalf("grpc server: %v", err)
		}
	}()

	httpSrv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		// WriteTimeout не задаём: SSE-watch etcd — долгоживущий поток.
	}

	log.Printf("Gamma-IaaS demo portal listening on %s (mode=%s)", cfg.HTTPAddr, cfg.Mode)
	if err := httpSrv.ListenAndServe(); err != nil {
		log.Fatalf("http server: %v", err)
	}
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

package store

import (
	"encoding/json"
	"strconv"
	"time"

	"gamma-iaas/internal/auth"
	"gamma-iaas/internal/domain"
)

// SeedDemo наполняет хранилище демо-данными Gamma-IaaS (PLAN.md §14):
// группы team-billing/team-trading, демо-пользователи (пароль "demo"),
// сервисы с типизированными схемами etcd, квоты, ресурсы, поды и логи,
// NetBox-пул 10.10.0.0/24, операции провижининга, VM, деплои и аудит.
//
// SeedDemo идемпотентна: повторный вызов заменяет демо-данные (см. Memory.Seed).
func SeedDemo(s Store) error {
	now := time.Now().UTC().Truncate(time.Second)
	at := func(d time.Duration) time.Time { return now.Add(d) }

	const (
		demoPassword = "demo"
		h            = time.Hour
		day          = 24 * time.Hour
	)
	demoHash := auth.HashPassword(demoPassword)

	// --- Группы ---
	groups := []domain.Group{
		{ID: "g-billing", Name: "team-billing", Slug: "team-billing", CreatedAt: at(-7 * day)},
		{ID: "g-trading", Name: "team-trading", Slug: "team-trading", CreatedAt: at(-7 * day)},
	}

	// --- Пользователи и членства ---
	users := []domain.User{
		{ID: "u-admin", Login: "admin", Name: "Администратор портала", PasswordHash: demoHash, IsAdmin: true},
		{ID: "u-lead-billing", Login: "lead-billing", Name: "Анна Соколова", PasswordHash: demoHash},
		{ID: "u-dev-billing", Login: "dev-billing", Name: "Дмитрий Орлов", PasswordHash: demoHash},
		{ID: "u-lead-trading", Login: "lead-trading", Name: "Мария Волкова", PasswordHash: demoHash},
		{ID: "u-dev-trading", Login: "dev-trading", Name: "Сергей Лебедев", PasswordHash: demoHash},
	}
	memberships := []domain.Membership{
		{UserID: "u-lead-billing", GroupID: "g-billing", Role: domain.RoleOwner},
		{UserID: "u-dev-billing", GroupID: "g-billing", Role: domain.RoleMember},
		{UserID: "u-lead-trading", GroupID: "g-trading", Role: domain.RoleOwner},
		{UserID: "u-dev-trading", GroupID: "g-trading", Role: domain.RoleMember},
	}

	// --- Сервисы ---
	services := []domain.Service{
		{
			ID:          "s-billing-api",
			GroupID:     "g-billing",
			Name:        "Billing API",
			Slug:        "billing-api",
			Description: "REST API биллинга: счета, платежи, тарифы. Использует PostgreSQL, Kafka и Redis.",
			RepoURL:     "https://gitlab.gamma.local/team-billing/billing-api.git",
			DocsURL:     "https://docs.gamma.local/iaas/services/billing-api",
			GrafanaURL:  "https://grafana.gamma.local/d/billing-api",
			EtcdPrefix:  "/gamma/services/billing-api/config/",
			Status:      domain.ServiceActive,
			ProtoFiles: []string{
				"proto-examples/billing/billing-api.proto",
				"proto-examples/billing/billing-events.proto",
			},
			SettingsSchema: []domain.SettingSchema{
				{Key: "log.level", Type: domain.SettingString, Default: "info", Description: "Уровень логирования сервиса", Validation: "oneof:debug,info,warn,error"},
				{Key: "http.port", Type: domain.SettingInt, Default: "8080", Description: "Порт HTTP-сервера", Validation: "range:1024..65535"},
				{Key: "http.timeout", Type: domain.SettingDuration, Default: "30s", Description: "Таймаут обработки HTTP-запроса", Validation: "duration"},
				{Key: "rate.limit.rps", Type: domain.SettingFloat, Default: "25.5", Description: "Лимит запросов в секунду на инстанс", Validation: "min:0"},
				{Key: "kafka.consumer.enabled", Type: domain.SettingBool, Default: "true", Description: "Включить Kafka-консьюмер"},
				{Key: "db.pool", Type: domain.SettingJSON, Default: `{"max_open":20,"max_idle":5}`, Description: "Пул соединений PostgreSQL", Validation: "json"},
				{Key: "cache.max_size", Type: domain.SettingSize, Default: "128Mi", Description: "Максимальный размер Redis-кэша", Validation: "size"},
			},
			CreatedAt: at(-72 * h),
		},
		{
			ID:          "s-billing-worker",
			GroupID:     "g-billing",
			Name:        "Billing Worker",
			Slug:        "billing-worker",
			Description: "Фоновый воркер биллинга: начисления, ретраи и сверка платежей.",
			RepoURL:     "https://gitlab.gamma.local/team-billing/billing-worker.git",
			DocsURL:     "https://docs.gamma.local/iaas/services/billing-worker",
			GrafanaURL:  "https://grafana.gamma.local/d/billing-worker",
			EtcdPrefix:  "/gamma/services/billing-worker/config/",
			Status:      domain.ServiceActive,
			ProtoFiles:  []string{"proto-examples/billing/billing-worker.proto"},
			SettingsSchema: []domain.SettingSchema{
				{Key: "log.level", Type: domain.SettingString, Default: "info", Description: "Уровень логирования воркера", Validation: "oneof:debug,info,warn,error"},
				{Key: "workers.count", Type: domain.SettingInt, Default: "4", Description: "Число горутин-воркеров", Validation: "range:1..64"},
				{Key: "retry.backoff", Type: domain.SettingDuration, Default: "5s", Description: "Базовая пауза между ретраями", Validation: "duration"},
				{Key: "retry.factor", Type: domain.SettingFloat, Default: "1.5", Description: "Множитель экспоненциального backoff", Validation: "range:1.0..10.0"},
				{Key: "metrics.enabled", Type: domain.SettingBool, Default: "true", Description: "Экспортировать метрики Prometheus"},
				{Key: "retry.policy", Type: domain.SettingJSON, Default: `{"max_attempts":5,"backoff":"exponential"}`, Description: "Политика ретраев обработки начислений", Validation: "json"},
				{Key: "queue.max_size", Type: domain.SettingSize, Default: "256Mi", Description: "Максимальный размер очереди задач", Validation: "size"},
			},
			CreatedAt: at(-48 * h),
		},
		{
			ID:          "s-trading-matching",
			GroupID:     "g-trading",
			Name:        "Trading Matching",
			Slug:        "trading-matching",
			Description: "Ядро матчинга заявок торговой платформы.",
			RepoURL:     "https://gitlab.gamma.local/team-trading/trading-matching.git",
			DocsURL:     "https://docs.gamma.local/iaas/services/trading-matching",
			GrafanaURL:  "https://grafana.gamma.local/d/trading-matching",
			EtcdPrefix:  "/gamma/services/trading-matching/config/",
			Status:      domain.ServiceActive,
			ProtoFiles: []string{
				"proto-examples/trading/trading-matching.proto",
				"proto-examples/trading/trading-events.proto",
			},
			SettingsSchema: []domain.SettingSchema{
				{Key: "engine.mode", Type: domain.SettingString, Default: "prod", Description: "Режим движка матчинга", Validation: "oneof:prod,paper"},
				{Key: "engine.threads", Type: domain.SettingInt, Default: "8", Description: "Число потоков матчинга", Validation: "range:1..64"},
				{Key: "matching.latency.target", Type: domain.SettingDuration, Default: "5ms", Description: "Целевая задержка матчинга", Validation: "duration"},
				{Key: "risk.spread.factor", Type: domain.SettingFloat, Default: "0.015", Description: "Коэффициент спреда для риск-проверки", Validation: "range:0..1"},
				{Key: "audit.enabled", Type: domain.SettingBool, Default: "true", Description: "Писать аудит каждой сделки"},
				{Key: "engine.rules", Type: domain.SettingJSON, Default: `{"max_order_qty":100000,"price_bands":5}`, Description: "Правила валидации заявок", Validation: "json"},
				{Key: "snapshot.max_size", Type: domain.SettingSize, Default: "2Gi", Description: "Размер снапшота стакана", Validation: "size"},
			},
			CreatedAt: at(-48 * h),
		},
		{
			ID:          "s-trading-risk",
			GroupID:     "g-trading",
			Name:        "Trading Risk",
			Slug:        "trading-risk",
			Description: "Риск-контроль и лимиты торговых операций.",
			RepoURL:     "https://gitlab.gamma.local/team-trading/trading-risk.git",
			DocsURL:     "https://docs.gamma.local/iaas/services/trading-risk",
			GrafanaURL:  "https://grafana.gamma.local/d/trading-risk",
			EtcdPrefix:  "/gamma/services/trading-risk/config/",
			// Сервис в статусе error: провижининг упал на шаге ansible_bootstrap
			// (демо для retry через POST /api/operations/{id}/retry).
			Status:     domain.ServiceError,
			ProtoFiles: []string{"proto-examples/trading/trading-risk.proto"},
			SettingsSchema: []domain.SettingSchema{
				{Key: "risk.model", Type: domain.SettingString, Default: "score-v2", Description: "Модель оценки риска", Validation: "oneof:score-v1,score-v2"},
				{Key: "risk.max.position", Type: domain.SettingInt, Default: "1000000", Description: "Максимальная позиция по инструменту", Validation: "min:0"},
				{Key: "risk.check.timeout", Type: domain.SettingDuration, Default: "200ms", Description: "Таймаут риск-проверки заявки", Validation: "duration"},
				{Key: "risk.var.confidence", Type: domain.SettingFloat, Default: "0.99", Description: "Доверительный уровень VaR", Validation: "range:0..1"},
				{Key: "risk.block.enabled", Type: domain.SettingBool, Default: "true", Description: "Блокировать заявки, нарушающие лимиты"},
				{Key: "limits", Type: domain.SettingJSON, Default: `{"max_daily_loss":5000000,"max_open_orders":500}`, Description: "Лимиты торгового дня", Validation: "json"},
				{Key: "cache.max_size", Type: domain.SettingSize, Default: "1Gi", Description: "Максимальный размер кэша лимитов", Validation: "size"},
			},
			CreatedAt: at(-48 * h),
		},
	}

	// --- Квоты групп (одинаковые для обеих команд) ---
	quotaLimits := []struct {
		rt    domain.ResourceType
		limit int
	}{
		{domain.ResourceCPU, 32},
		{domain.ResourceRAM, 64},
		{domain.ResourcePostgres, 5},
		{domain.ResourceKafka, 10},
		{domain.ResourceRedis, 3},
		{domain.ResourceMemcached, 3},
	}
	quotas := make([]domain.Quota, 0, len(groups)*len(quotaLimits))
	for _, g := range groups {
		for _, q := range quotaLimits {
			quotas = append(quotas, domain.Quota{GroupID: g.ID, ResourceType: q.rt, Limit: q.limit})
		}
	}

	// --- Ресурсы ---
	resources := []domain.Resource{
		{ID: "r-billing-api-pg", ServiceID: "s-billing-api", GroupID: "g-billing", Type: domain.ResourcePostgres, Name: "billing-api-db",
			Params: map[string]any{"size": "10Gi", "version": "16", "ha": false}, Status: "active", CreatedAt: at(-72*h + 10*time.Minute)},
		{ID: "r-billing-api-kafka", ServiceID: "s-billing-api", GroupID: "g-billing", Type: domain.ResourceKafka, Name: "billing-events",
			Params: map[string]any{"partitions": 3, "replicas": 1, "retention": "7d"}, Status: "active", CreatedAt: at(-71 * h)},
		{ID: "r-billing-api-redis", ServiceID: "s-billing-api", GroupID: "g-billing", Type: domain.ResourceRedis, Name: "billing-api-cache",
			Params: map[string]any{"size": "128Mi", "eviction": "allkeys-lru"}, Status: "active", CreatedAt: at(-70 * h)},
		{ID: "r-billing-worker-redis", ServiceID: "s-billing-worker", GroupID: "g-billing", Type: domain.ResourceRedis, Name: "billing-worker-queue",
			Params: map[string]any{"size": "64Mi", "eviction": "noeviction"}, Status: "active", CreatedAt: at(-47 * h)},
		{ID: "r-billing-worker-memcached", ServiceID: "s-billing-worker", GroupID: "g-billing", Type: domain.ResourceMemcached, Name: "billing-worker-cache",
			Params: map[string]any{"size": "256Mi"}, Status: "active", CreatedAt: at(-46 * h)},
		{ID: "r-trading-matching-pg", ServiceID: "s-trading-matching", GroupID: "g-trading", Type: domain.ResourcePostgres, Name: "trading-matching-db",
			Params: map[string]any{"size": "20Gi", "version": "16", "ha": true}, Status: "active", CreatedAt: at(-48*h + 20*time.Minute)},
		{ID: "r-trading-matching-kafka", ServiceID: "s-trading-matching", GroupID: "g-trading", Type: domain.ResourceKafka, Name: "trading-orders",
			Params: map[string]any{"partitions": 6, "replicas": 1, "retention": "3d"}, Status: "active", CreatedAt: at(-47 * h)},
		{ID: "r-trading-matching-redis", ServiceID: "s-trading-matching", GroupID: "g-trading", Type: domain.ResourceRedis, Name: "trading-matching-cache",
			Params: map[string]any{"size": "256Mi", "eviction": "allkeys-lru"}, Status: "active", CreatedAt: at(-46 * h)},
	}

	// --- Поды (мок k8s) и логи ---
	pods := []domain.Pod{
		{ID: "pod-billing-api-1", ServiceID: "s-billing-api", Name: "billing-api-7d9c8f4b6-2xk9p", Namespace: "billing", Status: "Running",
			Image: "registry.gamma.local/team-billing/billing-api:1.4.2", Restarts: 0, StartedAt: at(-4 * h)},
		{ID: "pod-billing-api-2", ServiceID: "s-billing-api", Name: "billing-api-7d9c8f4b6-8m2qd", Namespace: "billing", Status: "Running",
			Image: "registry.gamma.local/team-billing/billing-api:1.4.2", Restarts: 0, StartedAt: at(-4*h + 10*time.Second)},
		{ID: "pod-billing-worker-1", ServiceID: "s-billing-worker", Name: "billing-worker-5c8b7d9f6-4ltxq", Namespace: "billing", Status: "Running",
			Image: "registry.gamma.local/team-billing/billing-worker:2.1.0", Restarts: 1, StartedAt: at(-24 * h)},
		{ID: "pod-trading-matching-1", ServiceID: "s-trading-matching", Name: "trading-matching-6f7d8c9b5-hz2pl", Namespace: "trading", Status: "Running",
			Image: "registry.gamma.local/team-trading/trading-matching:3.0.1", Restarts: 0, StartedAt: at(-26 * h)},
		{ID: "pod-trading-matching-2", ServiceID: "s-trading-matching", Name: "trading-matching-6f7d8c9b5-q7wrn", Namespace: "trading", Status: "Running",
			Image: "registry.gamma.local/team-trading/trading-matching:3.0.1", Restarts: 0, StartedAt: at(-26*h + 5*time.Second)},
		{ID: "pod-trading-risk-1", ServiceID: "s-trading-risk", Name: "trading-risk-7b9c6d5f4-x2m8k", Namespace: "trading", Status: "CrashLoopBackOff",
			Image: "registry.gamma.local/team-trading/trading-risk:0.9.0", Restarts: 5, StartedAt: at(-2 * h)},
	}

	type logSeed struct {
		podID, level, source, message string
		offset                        time.Duration
	}
	logSeeds := []logSeed{
		// billing-api (pod 1)
		{"pod-billing-api-1", "info", "app", "HTTP-сервер запущен на :8080", -4 * h},
		{"pod-billing-api-1", "info", "app", "Подключение к PostgreSQL billing-api-db установлено", -4*h + 5*time.Second},
		{"pod-billing-api-1", "info", "app", "Kafka-консьюмер запущен: топик billing-events, партиций 3", -4*h + 10*time.Second},
		{"pod-billing-api-1", "warn", "app", "Пул соединений с БД заполнен на 80% (16/20)", -45 * time.Minute},
		{"pod-billing-api-1", "info", "access", "GET /api/v1/invoices?limit=50 200 12ms", -20 * time.Minute},
		{"pod-billing-api-1", "info", "access", "POST /api/v1/payments 201 34ms", -10 * time.Minute},
		// billing-api (pod 2)
		{"pod-billing-api-2", "info", "app", "HTTP-сервер запущен на :8080", -4*h + 15*time.Second},
		{"pod-billing-api-2", "info", "healthcheck", "healthcheck OK", -5 * time.Minute},
		{"pod-billing-api-2", "info", "access", "GET /healthz 200 1ms", -2 * time.Minute},
		// billing-worker
		{"pod-billing-worker-1", "info", "app", "Воркер запущен, горутин-воркеров: 4", -24 * h},
		{"pod-billing-worker-1", "warn", "app", "Повтор обработки начисления invoice=1042, попытка 2/5", -20 * h},
		{"pod-billing-worker-1", "info", "app", "Начисление invoice=1042 обработано", -20*h + 5*time.Second},
		{"pod-billing-worker-1", "info", "app", "Очередь billing-events: lag=0", -5 * time.Minute},
		// trading-matching (pod 1)
		{"pod-trading-matching-1", "info", "app", "Движок матчинга запущен, потоков: 8", -26 * h},
		{"pod-trading-matching-1", "info", "app", "Matching engine ready: загружено 12 инструментов", -26*h + 30*time.Second},
		{"pod-trading-matching-1", "info", "app", "Сделка #884213: BUY 10 SBER @ 271.50", -2 * h},
		{"pod-trading-matching-1", "info", "app", "Сделка #884214: SELL 25 GAZP @ 128.40", -5 * time.Minute},
		// trading-matching (pod 2)
		{"pod-trading-matching-2", "info", "app", "Движок матчинга запущен, потоков: 8", -26*h + 5*time.Second},
		{"pod-trading-matching-2", "warn", "app", "Задержка матчинга 8.2ms превышает целевые 5ms", -3 * h},
		{"pod-trading-matching-2", "info", "healthcheck", "healthcheck OK", -1 * h},
		// trading-risk: под в CrashLoopBackOff после падения провижининга
		{"pod-trading-risk-1", "info", "app", "Сервис риск-контроля запускается...", -2 * h},
		{"pod-trading-risk-1", "error", "app", "Не удалось подключиться к БД trading-risk-db: connection refused", -2*h + 2*time.Second},
		{"pod-trading-risk-1", "error", "app", "Запуск прерван: конфигурация из etcd не применена (ansible bootstrap failed)", -119 * time.Minute},
		{"pod-trading-risk-1", "warn", "infrastructure", "kubelet: контейнер перезапускается (restart #5)", -118 * time.Minute},
	}
	podLogs := make([]domain.PodLog, 0, len(logSeeds))
	for i, ls := range logSeeds {
		podLogs = append(podLogs, domain.PodLog{
			ID:      "log-" + strconv.Itoa(i+1),
			PodID:   ls.podID,
			TS:      at(ls.offset),
			Level:   ls.level,
			Message: ls.message,
			Source:  ls.source,
		})
	}

	// --- NetBox-пул ---
	pools := []domain.NetBoxPool{
		{ID: "pool-vm-main", CIDR: "10.10.0.0/24", Description: "Пул IP для ВМ Gamma-IaaS (демо, аналог NetBox)"},
	}

	// --- Операции провижининга ---
	// Шаги соответствуют workflow из PLAN.md §7.
	//
	// Для op-trading-risk кладём Params в формате workflow.Request (JSON-строка)
	// и минимальный Result (ip/vm_id): это позволяет демо-retry через движок
	// продолжить операцию с места падения (шаги check_quota/netbox_allocate_ip/
	// create_vm уже done и будут переиспользованы; список шагов — 7 из stepOrder).
	var tradingRiskService domain.Service
	for _, svc := range services {
		if svc.ID == "s-trading-risk" {
			tradingRiskService = svc
			break
		}
	}
	tradingRiskReq, _ := json.Marshal(map[string]any{
		"idempotency_key": "seed:create:trading-risk",
		"group_id":        "g-trading",
		"user_id":         "u-lead-trading",
		"type":            "create_service",
		"service":         tradingRiskService,
		"service_id":      "s-trading-risk",
	})
	ops := []domain.Operation{
		{
			ID:             "op-billing-api",
			IdempotencyKey: "seed:create:billing-api",
			GroupID:        "g-billing",
			ServiceID:      "s-billing-api",
			Type:           "create_service",
			Status:         domain.OpActive,
			Steps: provisionSteps(at(-72*h+10*time.Minute), map[string]string{
				"check_quota":         "Квоты группы team-billing в норме",
				"netbox_allocate_ip":  "Выделен IP 10.10.0.1",
				"create_vm":           "VM billing-api-vm-01 создана (2 vCPU / 4 GiB)",
				"ansible_bootstrap":   "Ansible playbook bootstrap.yml выполнен",
				"gitlab_deploy":       "Задеплоен коммит 3c4d5e6f (billing-api:1.4.2)",
				"provision_resources": "Подготовлены ресурсы: postgres_db, kafka_topic, redis",
				"finalize":            "Сервис активен, отчёт ассистента сформирован",
			}, "", ""),
			Result: map[string]any{
				"address": "10.10.0.1",
				"endpoints": []string{
					"http://10.10.0.1:8080",
					"grpc://10.10.0.1:50051",
					"http://10.10.0.1:9090/metrics",
				},
				"links": []string{
					"/api/services/s-billing-api",
					"https://grafana.gamma.local/d/billing-api",
					"https://docs.gamma.local/iaas/services/billing-api",
				},
				"message": "Виртуалка billing-api поднята, адрес 10.10.0.1. Доступны ручки: REST http://10.10.0.1:8080, gRPC 10.10.0.1:50051, метрики http://10.10.0.1:9090/metrics.",
			},
			CreatedAt: at(-72*h + 10*time.Minute),
			UpdatedAt: at(-72*h + 13*time.Minute),
		},
		{
			ID:             "op-billing-worker",
			IdempotencyKey: "seed:create:billing-worker",
			GroupID:        "g-billing",
			ServiceID:      "s-billing-worker",
			Type:           "create_service",
			Status:         domain.OpActive,
			Steps: provisionSteps(at(-48*h+10*time.Minute), map[string]string{
				"check_quota":         "Квоты группы team-billing в норме",
				"netbox_allocate_ip":  "Выделен IP 10.10.0.2",
				"create_vm":           "VM billing-worker-vm-01 создана (1 vCPU / 2 GiB)",
				"ansible_bootstrap":   "Ansible playbook bootstrap.yml выполнен",
				"gitlab_deploy":       "Задеплоен коммит 7e8f9a0b (billing-worker:2.1.0)",
				"provision_resources": "Подготовлены ресурсы: redis, memcached",
				"finalize":            "Сервис активен, отчёт ассистента сформирован",
			}, "", ""),
			Result: map[string]any{
				"address":   "10.10.0.2",
				"endpoints": []string{"http://10.10.0.2:8080", "grpc://10.10.0.2:50051"},
				"links": []string{
					"/api/services/s-billing-worker",
					"https://grafana.gamma.local/d/billing-worker",
				},
				"message": "Виртуалка billing-worker поднята, адрес 10.10.0.2. Доступны ручки: REST http://10.10.0.2:8080, gRPC 10.10.0.2:50051.",
			},
			CreatedAt: at(-48*h + 10*time.Minute),
			UpdatedAt: at(-48*h + 13*time.Minute),
		},
		{
			ID:             "op-trading-matching",
			IdempotencyKey: "seed:create:trading-matching",
			GroupID:        "g-trading",
			ServiceID:      "s-trading-matching",
			Type:           "create_service",
			Status:         domain.OpActive,
			Steps: provisionSteps(at(-48*h+20*time.Minute), map[string]string{
				"check_quota":         "Квоты группы team-trading в норме",
				"netbox_allocate_ip":  "Выделен IP 10.10.0.3",
				"create_vm":           "VM trading-matching-vm-01 создана (4 vCPU / 8 GiB)",
				"ansible_bootstrap":   "Ansible playbook bootstrap.yml выполнен",
				"gitlab_deploy":       "Задеплоен коммит 5a6b7c8d (trading-matching:3.0.1)",
				"provision_resources": "Подготовлены ресурсы: postgres_db, kafka_topic, redis",
				"finalize":            "Сервис активен, отчёт ассистента сформирован",
			}, "", ""),
			Result: map[string]any{
				"address":   "10.10.0.3",
				"endpoints": []string{"http://10.10.0.3:8080", "grpc://10.10.0.3:50051"},
				"links": []string{
					"/api/services/s-trading-matching",
					"https://grafana.gamma.local/d/trading-matching",
				},
				"message": "Виртуалка trading-matching поднята, адрес 10.10.0.3. Доступны ручки: REST http://10.10.0.3:8080, gRPC 10.10.0.3:50051.",
			},
			CreatedAt: at(-48*h + 20*time.Minute),
			UpdatedAt: at(-48*h + 23*time.Minute),
		},
		{
			// Демо-ошибка: провижининг упал на ansible_bootstrap; retry вернёт в provisioning.
			ID:             "op-trading-risk",
			IdempotencyKey: "seed:create:trading-risk",
			GroupID:        "g-trading",
			ServiceID:      "s-trading-risk",
			Type:           "create_service",
			Status:         domain.OpError,
			Error:          "шаг ansible_bootstrap: playbook bootstrap.yml завершился с ошибкой (timeout 30s)",
			Params:         map[string]any{"request": string(tradingRiskReq)},
			Result: map[string]any{
				"ip":    "10.10.0.4",
				"vm_id": "vm-trading-risk",
			},
			Steps: provisionSteps(at(-2*h), map[string]string{
				"check_quota":        "Квоты группы team-trading в норме",
				"netbox_allocate_ip": "Выделен IP 10.10.0.4",
				"create_vm":          "VM trading-risk-vm-01 создана (2 vCPU / 4 GiB)",
			}, "ansible_bootstrap", "timeout: не удалось подключиться к localhost:22"),
			CreatedAt: at(-2 * h),
			UpdatedAt: at(-2*h + 2*time.Minute),
		},
		{
			// Пример операции add_resource (быстрая, без создания VM).
			ID:             "op-billing-api-redis",
			IdempotencyKey: "seed:add-resource:billing-api-redis",
			GroupID:        "g-billing",
			ServiceID:      "s-billing-api",
			Type:           "add_resource",
			Status:         domain.OpActive,
			Steps: []domain.OperationStep{
				{Name: "check_quota", Status: domain.StepDone, Message: "Квота redis: 2/3", StartedAt: at(-24 * h), FinishedAt: at(-24*h + 5*time.Second)},
				{Name: "provision_resources", Status: domain.StepDone, Message: "Ресурс redis billing-api-cache подключён к сервису billing-api", StartedAt: at(-24*h + 5*time.Second), FinishedAt: at(-24*h + 25*time.Second)},
				{Name: "finalize", Status: domain.StepDone, Message: "Ресурс подключён к сервису billing-api", StartedAt: at(-24*h + 25*time.Second), FinishedAt: at(-24*h + 30*time.Second)},
			},
			Result: map[string]any{
				"address": "10.10.0.1",
				"links":   []string{"/api/services/s-billing-api"},
				"message": "Ресурс redis billing-api-cache подключён к сервису billing-api.",
			},
			CreatedAt: at(-24 * h),
			UpdatedAt: at(-24*h + 30*time.Second),
		},
	}

	// --- Виртуальные машины (мок VX) ---
	vms := []domain.VM{
		{ID: "vm-billing-api", ServiceID: "s-billing-api", OperationID: "op-billing-api", Name: "billing-api-vm-01",
			IP: "10.10.0.1", CPU: 2, RAM: 4, Provider: "vx", Status: "running", CreatedAt: at(-72*h + 11*time.Minute)},
		{ID: "vm-billing-worker", ServiceID: "s-billing-worker", OperationID: "op-billing-worker", Name: "billing-worker-vm-01",
			IP: "10.10.0.2", CPU: 1, RAM: 2, Provider: "vx", Status: "running", CreatedAt: at(-48*h + 11*time.Minute)},
		{ID: "vm-trading-matching", ServiceID: "s-trading-matching", OperationID: "op-trading-matching", Name: "trading-matching-vm-01",
			IP: "10.10.0.3", CPU: 4, RAM: 8, Provider: "vx", Status: "running", CreatedAt: at(-48*h + 21*time.Minute)},
		{ID: "vm-trading-risk", ServiceID: "s-trading-risk", OperationID: "op-trading-risk", Name: "trading-risk-vm-01",
			IP: "10.10.0.4", CPU: 2, RAM: 4, Provider: "vx", Status: "running", CreatedAt: at(-2*h + time.Minute)},
	}

	// --- Деплои (мок GitLab) ---
	deploys := []domain.Deploy{
		{
			ID: "dep-billing-api-1", ServiceID: "s-billing-api",
			RepoURL: "https://gitlab.gamma.local/team-billing/billing-api.git", Branch: "main",
			CommitSHA: "9f1c2a7b4e5d6f708192a3b4c5d6e7f801234567", Status: "success",
			Log:       "Cloning repository...\nBuilding image billing-api:1.4.1...\nPushing to registry.gamma.local/team-billing/billing-api:1.4.1\nRolling update deployment billing-api...\nDeployment successful",
			CreatedAt: at(-72*h + 12*time.Minute),
		},
		{
			ID: "dep-billing-api-2", ServiceID: "s-billing-api",
			RepoURL: "https://gitlab.gamma.local/team-billing/billing-api.git", Branch: "main",
			CommitSHA: "3c4d5e6f7a8b9c0d1e2f3a4b5c6d7e8f9a0b1c2d", Status: "success",
			Log:       "Cloning repository...\nBuilding image billing-api:1.4.2...\nPushing to registry.gamma.local/team-billing/billing-api:1.4.2\nRolling update deployment billing-api...\nDeployment successful",
			CreatedAt: at(-4 * h),
		},
		{
			ID: "dep-billing-worker-1", ServiceID: "s-billing-worker",
			RepoURL: "https://gitlab.gamma.local/team-billing/billing-worker.git", Branch: "main",
			CommitSHA: "7e8f9a0b1c2d3e4f5a6b7c8d9e0f1a2b3c4d5e6f", Status: "success",
			Log:       "Cloning repository...\nBuilding image billing-worker:2.1.0...\nPushing to registry.gamma.local/team-billing/billing-worker:2.1.0\nRolling update deployment billing-worker...\nDeployment successful",
			CreatedAt: at(-48*h + 12*time.Minute),
		},
		{
			ID: "dep-trading-matching-1", ServiceID: "s-trading-matching",
			RepoURL: "https://gitlab.gamma.local/team-trading/trading-matching.git", Branch: "main",
			CommitSHA: "5a6b7c8d9e0f1a2b3c4d5e6f7a8b9c0d1e2f3a4b", Status: "success",
			Log:       "Cloning repository...\nBuilding image trading-matching:3.0.1...\nPushing to registry.gamma.local/team-trading/trading-matching:3.0.1\nRolling update deployment trading-matching...\nDeployment successful",
			CreatedAt: at(-48*h + 22*time.Minute),
		},
	}

	// --- Аудит ---
	audit := []domain.AuditLog{
		{ID: "aud-1", TS: at(-7 * day), UserID: "u-admin", GroupID: "", Action: "auth.login", Target: "u-admin", Detail: "Вход администратора"},
		{ID: "aud-2", TS: at(-72 * h), UserID: "u-lead-billing", GroupID: "g-billing", Action: "service.create", Target: "s-billing-api", Detail: "Создан сервис billing-api"},
		{ID: "aud-3", TS: at(-72*h + time.Minute), UserID: "u-lead-billing", GroupID: "g-billing", Action: "resource.order", Target: "r-billing-api-pg", Detail: "Заказан ресурс postgres_db billing-api-db"},
		{ID: "aud-4", TS: at(-71 * h), UserID: "u-lead-billing", GroupID: "g-billing", Action: "resource.order", Target: "r-billing-api-kafka", Detail: "Заказан ресурс kafka_topic billing-events"},
		{ID: "aud-5", TS: at(-70 * h), UserID: "u-lead-billing", GroupID: "g-billing", Action: "resource.order", Target: "r-billing-api-redis", Detail: "Заказан ресурс redis billing-api-cache"},
		{ID: "aud-6", TS: at(-48 * h), UserID: "u-lead-trading", GroupID: "g-trading", Action: "service.create", Target: "s-trading-matching", Detail: "Создан сервис trading-matching"},
		{ID: "aud-7", TS: at(-48*h + 20*time.Minute), UserID: "u-lead-trading", GroupID: "g-trading", Action: "resource.order", Target: "r-trading-matching-pg", Detail: "Заказан ресурс postgres_db trading-matching-db"},
		{ID: "aud-8", TS: at(-48*h + 21*time.Minute), UserID: "u-lead-trading", GroupID: "g-trading", Action: "service.create", Target: "s-trading-risk", Detail: "Создан сервис trading-risk"},
		{ID: "aud-9", TS: at(-24 * h), UserID: "u-lead-billing", GroupID: "g-billing", Action: "operation.completed", Target: "op-billing-api-redis", Detail: "Операция add_resource завершена: redis billing-api-cache подключён"},
		{ID: "aud-10", TS: at(-2*h + 2*time.Minute), UserID: "u-lead-trading", GroupID: "g-trading", Action: "operation.failed", Target: "op-trading-risk", Detail: "Операция завершилась ошибкой на шаге ansible_bootstrap: timeout 30s"},
		{ID: "aud-11", TS: at(-30 * time.Minute), UserID: "u-dev-billing", GroupID: "g-billing", Action: "etcd.update", Target: "/gamma/services/billing-api/config/http.port", Detail: "http.port: 8080 → 8081"},
	}

	return s.Seed(domain.SeedData{
		Groups:      groups,
		Users:       users,
		Memberships: memberships,
		Services:    services,
		Quotas:      quotas,
		Resources:   resources,
		Pods:        pods,
		PodLogs:     podLogs,
		NetBoxPools: pools,
		Operations:  ops,
		VMs:         vms,
		Deploys:     deploys,
		AuditLogs:   audit,
	})
}

// stepOrder — имена шагов провижининга в порядке выполнения (PLAN.md §7).
var stepOrder = []string{
	"check_quota",
	"netbox_allocate_ip",
	"create_vm",
	"ansible_bootstrap",
	"gitlab_deploy",
	"provision_resources",
	"finalize",
}

// provisionSteps строит список шагов провижининга.
//   - failAt == "" — все шаги выполнены;
//   - failAt != "" — шаги до failAt выполнены, failAt в статусе error, остальные pending.
func provisionSteps(start time.Time, messages map[string]string, failAt, failMsg string) []domain.OperationStep {
	steps := make([]domain.OperationStep, 0, len(stepOrder))
	ts := start
	failed := false
	for _, name := range stepOrder {
		if failed {
			steps = append(steps, domain.OperationStep{Name: name, Status: domain.StepPending})
			continue
		}
		if failAt == name {
			steps = append(steps, domain.OperationStep{
				Name:       name,
				Status:     domain.StepError,
				Message:    failMsg,
				StartedAt:  ts,
				FinishedAt: ts.Add(30 * time.Second),
			})
			ts = ts.Add(30 * time.Second)
			failed = true
			continue
		}
		steps = append(steps, domain.OperationStep{
			Name:       name,
			Status:     domain.StepDone,
			Message:    messages[name],
			StartedAt:  ts,
			FinishedAt: ts.Add(20 * time.Second),
		})
		ts = ts.Add(25 * time.Second)
	}
	return steps
}

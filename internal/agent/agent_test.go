package agent

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"gamma-iaas/internal/domain"
	"gamma-iaas/internal/llm"
	"gamma-iaas/internal/settings"
	"gamma-iaas/internal/store"
	"gamma-iaas/internal/workflow"
)

// --- общие тестовые данные ---

var (
	billingLead = domain.User{ID: "u-lead-billing", Login: "lead-billing", Name: "Анна Соколова"}
	adminUser   = domain.User{ID: "u-admin", Login: "admin", Name: "Администратор", IsAdmin: true}
	tradingDev  = domain.User{ID: "u-dev-trading", Login: "dev-trading", Name: "Сергей Лебедев"}
)

// billingMS — членства billingLead (только g-billing).
func billingMS() []domain.Membership {
	return []domain.Membership{
		{UserID: "u-lead-billing", GroupID: "g-billing", Role: domain.RoleOwner},
	}
}

// tradingMS — членства tradingDev (только g-trading).
func tradingMS() []domain.Membership {
	return []domain.Membership{
		{UserID: "u-dev-trading", GroupID: "g-trading", Role: domain.RoleMember},
	}
}

// newHarness — агент на SeedDemo + настоящий workflow.Engine + StubLLM.
func newHarness(t *testing.T, tweak ...func(*Options)) (*Agent, store.Store) {
	t.Helper()
	base := store.NewMemory()
	if err := store.SeedDemo(base); err != nil {
		t.Fatalf("SeedDemo: %v", err)
	}
	eng := workflow.New(workflow.Options{Store: base, StuckAfter: time.Minute, RunTimeout: 5 * time.Second})
	opts := Options{
		Store:       base,
		Engine:      eng,
		LLM:         llm.NewStub(),
		Now:         time.Now,
		WaitTimeout: 3 * time.Second,
	}
	for _, fn := range tweak {
		fn(&opts)
	}
	ag := New(opts)
	if ag == nil {
		t.Fatal("New returned nil")
	}
	return ag, base
}

func countOps(t *testing.T, st store.Store, groupID string) int {
	t.Helper()
	ops, err := st.ListOperationsByGroup(groupID)
	if err != nil {
		t.Fatalf("ListOperationsByGroup(%s): %v", groupID, err)
	}
	return len(ops)
}

func findResource(resources []domain.Resource, typ domain.ResourceType, name string) (domain.Resource, bool) {
	for _, r := range resources {
		if r.Type == typ && r.Name == name {
			return r, true
		}
	}
	return domain.Resource{}, false
}

// --- 1. create_service через StubLLM + реальный workflow ---

func TestHandleCreateService(t *testing.T) {
	ag, st := newHarness(t)
	ctx := context.Background()
	opsBefore := countOps(t, st, "g-billing")

	res, err := ag.Handle(ctx, billingLead, billingMS(), "g-billing", "нужен новый сервис payments с постгресом и redis")
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if res.Intent.Action != "create_service" || res.Intent.ServiceName != "payments" {
		t.Fatalf("Intent = %+v", res.Intent)
	}
	if len(res.Intent.Resources) != 2 || res.Intent.Resources[0].Type != "postgres_db" || res.Intent.Resources[1].Type != "redis" {
		t.Fatalf("Intent.Resources = %+v", res.Intent.Resources)
	}
	if res.Operation == nil {
		t.Fatalf("Result.Operation = nil, Reply = %q", res.Reply)
	}
	op := *res.Operation
	if op.Type != workflow.TypeCreateService || op.Status != domain.OpActive || op.Error != "" {
		t.Fatalf("operation = %+v", op)
	}
	if op.GroupID != "g-billing" || op.ServiceID == "" {
		t.Fatalf("operation group/service = %q/%q", op.GroupID, op.ServiceID)
	}
	if got := countOps(t, st, "g-billing"); got != opsBefore+1 {
		t.Fatalf("операций в группе = %d, want %d", got, opsBefore+1)
	}

	// Сервис собран агентом.
	svc, err := st.GetService(op.ServiceID)
	if err != nil {
		t.Fatalf("сервис не создан: %v", err)
	}
	if svc.Name != "payments" || svc.Slug != "payments" || svc.GroupID != "g-billing" {
		t.Fatalf("service = %+v", svc)
	}
	if svc.Status != domain.ServiceActive {
		t.Fatalf("service status = %q, want active", svc.Status)
	}
	if svc.EtcdPrefix != "/gamma/services/payments/config/" {
		t.Errorf("EtcdPrefix = %q", svc.EtcdPrefix)
	}
	if svc.DocsURL == "" || svc.GrafanaURL == "" || svc.Description == "" {
		t.Errorf("service: пустые DocsURL/GrafanaURL/Description: %+v", svc)
	}
	// Схема настроек по умолчанию: 4 ключа с типами/дефолтами/правилами.
	wantSchema := []struct {
		key        string
		typ        domain.SettingType
		def        string
		validation string
	}{
		{"log.level", domain.SettingString, "info", "oneof:debug,info,warn,error"},
		{"http.port", domain.SettingInt, "8080", "range:1024..65535"},
		{"http.timeout", domain.SettingDuration, "30s", "duration"},
		{"cache.max_size", domain.SettingSize, "128Mi", "size"},
	}
	if len(svc.SettingsSchema) != len(wantSchema) {
		t.Fatalf("SettingsSchema = %+v, want %d ключей", svc.SettingsSchema, len(wantSchema))
	}
	byKey := map[string]domain.SettingSchema{}
	for _, s := range svc.SettingsSchema {
		byKey[s.Key] = s
	}
	for _, w := range wantSchema {
		s, ok := byKey[w.key]
		if !ok {
			t.Errorf("в SettingsSchema нет ключа %q", w.key)
			continue
		}
		if s.Type != w.typ || s.Default != w.def || s.Validation != w.validation || s.Description == "" {
			t.Errorf("schema[%q] = %+v, want type=%q default=%q validation=%q + описание", w.key, s, w.typ, w.def, w.validation)
		}
	}
	// Схема согласована с валидатором настроек.
	if err := settings.ValidateAll(svc.SettingsSchema, settings.Defaults(svc.SettingsSchema)); err != nil {
		t.Errorf("дефолты схемы агента не проходят settings.ValidateAll: %v", err)
	}

	// Ресурсы с именами по умолчанию и квотой группы.
	vmList, err := st.ListVMsByService(op.ServiceID)
	if err != nil || len(vmList) != 1 {
		t.Fatalf("VMs = %+v, %v, want 1", vmList, err)
	}
	vm := vmList[0]
	resources, err := st.ListResourcesByService(op.ServiceID)
	if err != nil || len(resources) != 2 {
		t.Fatalf("resources = %+v, %v, want 2", resources, err)
	}
	if _, ok := findResource(resources, domain.ResourcePostgres, "payments-db"); !ok {
		t.Errorf("нет ресурса postgres_db payments-db: %+v", resources)
	}
	if r, ok := findResource(resources, domain.ResourceRedis, "payments-cache"); !ok || r.GroupID != "g-billing" {
		t.Errorf("нет ресурса redis payments-cache в g-billing: %+v", resources)
	}

	// Reply содержит отчёт: адрес, ручки, сообщение, имя сервиса.
	httpURL := "http://" + vm.IP + ":8080"
	grpcURL := "grpc://" + vm.IP + ":50051"
	for _, want := range []string{"Создаю сервис", "payments", httpURL, grpcURL, "Виртуалка поднялась", vm.IP} {
		if !strings.Contains(res.Reply, want) {
			t.Errorf("Reply не содержит %q:\n%s", want, res.Reply)
		}
	}
	if res.Operation.Status != domain.OpActive {
		t.Errorf("Result.Operation.Status = %q, want active", res.Operation.Status)
	}
	if op.Result["address"] != httpURL {
		t.Errorf("op.Result[address] = %v, want %s", op.Result["address"], httpURL)
	}
}

// --- 2. add_resource ---

func TestHandleAddResource(t *testing.T) {
	ag, st := newHarness(t)
	ctx := context.Background()

	before, _ := st.ListResourcesByService("s-billing-api")
	if len(before) != 3 {
		t.Fatalf("seed resources s-billing-api = %d, want 3", len(before))
	}

	res, err := ag.Handle(ctx, billingLead, billingMS(), "g-billing", "добавь billing-api memcached")
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if res.Intent.Action != "add_resource" || res.Intent.ServiceName != "billing-api" {
		t.Fatalf("Intent = %+v", res.Intent)
	}
	if res.Operation == nil {
		t.Fatalf("Result.Operation = nil, Reply = %q", res.Reply)
	}
	op := *res.Operation
	if op.Type != workflow.TypeAddResource || op.Status != domain.OpActive || op.ServiceID != "s-billing-api" || op.GroupID != "g-billing" {
		t.Fatalf("operation = %+v", op)
	}

	after, err := st.ListResourcesByService("s-billing-api")
	if err != nil || len(after) != 4 {
		t.Fatalf("ресурсов у s-billing-api = %d, %v, want 4", len(after), err)
	}
	added, ok := findResource(after, domain.ResourceMemcached, "billing-api-memcached")
	if !ok {
		t.Fatalf("не добавлен memcached billing-api-memcached: %+v", after)
	}
	if added.GroupID != "g-billing" || added.ServiceID != "s-billing-api" || added.Status != "active" {
		t.Fatalf("added resource = %+v", added)
	}
	// Reply: отчёт по существующей VM сервиса (seed: 10.10.0.1).
	for _, want := range []string{"Добавляю ресурсы", "Billing API", "billing-api", "http://10.10.0.1:8080", "grpc://10.10.0.1:50051"} {
		if !strings.Contains(res.Reply, want) {
			t.Errorf("Reply не содержит %q:\n%s", want, res.Reply)
		}
	}
}

func TestHandleAddResourceNotFound(t *testing.T) {
	ctx := context.Background()

	t.Run("service from intent not found", func(t *testing.T) {
		fake := &fakeLLM{intent: llm.Intent{
			Action:      "add_resource",
			ServiceName: "no-such-service",
			Resources:   []llm.ResourceRequest{{Type: "memcached"}},
		}}
		ag, st := newHarness(t, func(o *Options) { o.LLM = fake })
		before := countOps(t, st, "g-billing")
		res, err := ag.Handle(ctx, billingLead, billingMS(), "g-billing", "добавь no-such-service memcached")
		if err != nil {
			t.Fatalf("Handle: %v", err)
		}
		if res.Operation != nil {
			t.Fatalf("Operation = %+v, want nil (сервис не найден)", res.Operation)
		}
		if !strings.Contains(res.Reply, "Не нашёл сервис") || !strings.Contains(res.Reply, "no-such-service") {
			t.Fatalf("Reply = %q, want «Не нашёл сервис … no-such-service»", res.Reply)
		}
		if got := countOps(t, st, "g-billing"); got != before {
			t.Fatalf("операций = %d, want %d (операция не создаётся)", got, before)
		}
	})

	t.Run("foreign service is not visible in group context", func(t *testing.T) {
		ag, st := newHarness(t)
		before := countOps(t, st, "g-billing")
		// trading-matching не принадлежит g-billing → StubLLM не найдёт его в контексте группы.
		res, err := ag.Handle(ctx, billingLead, billingMS(), "g-billing", "добавь trading-matching memcached")
		if err != nil {
			t.Fatalf("Handle: %v", err)
		}
		if res.Operation != nil {
			t.Fatalf("Operation = %+v, want nil (чужой сервис)", res.Operation)
		}
		if !strings.Contains(res.Reply, "Не нашёл сервис") {
			t.Fatalf("Reply = %q, want «Не нашёл сервис …»", res.Reply)
		}
		if got := countOps(t, st, "g-billing"); got != before {
			t.Fatalf("операций = %d, want %d", got, before)
		}
	})

	t.Run("add_resource without resources asks for clarification", func(t *testing.T) {
		fake := &fakeLLM{intent: llm.Intent{Action: "add_resource", ServiceName: "billing-api"}}
		ag, st := newHarness(t, func(o *Options) { o.LLM = fake })
		before := countOps(t, st, "g-billing")
		res, err := ag.Handle(ctx, billingLead, billingMS(), "g-billing", "добавь что-нибудь billing-api")
		if err != nil {
			t.Fatalf("Handle: %v", err)
		}
		if res.Operation != nil {
			t.Fatalf("Operation = %+v, want nil", res.Operation)
		}
		if res.Reply == "" {
			t.Fatal("Reply пуст, want уточнение про ресурс")
		}
		if got := countOps(t, st, "g-billing"); got != before {
			t.Fatalf("операций = %d, want %d", got, before)
		}
	})
}

// --- 3. info / неизвестное действие ---

func TestHandleInfo(t *testing.T) {
	ag, st := newHarness(t)
	ctx := context.Background()
	before := countOps(t, st, "g-billing")

	res, err := ag.Handle(ctx, billingLead, billingMS(), "g-billing", "привет")
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if res.Intent.Action != "info" {
		t.Fatalf("Intent.Action = %q, want info", res.Intent.Action)
	}
	if res.Operation != nil {
		t.Fatalf("Operation = %+v, want nil", res.Operation)
	}
	if res.Reply == "" || !strings.Contains(strings.ToLower(res.Reply), "сервис") {
		t.Fatalf("Reply = %q, want подсказку про сервисы", res.Reply)
	}
	if got := countOps(t, st, "g-billing"); got != before {
		t.Fatalf("info создал операцию: %d → %d", before, got)
	}

	// Неизвестное действие от LLM трактуется как подсказка.
	fake := &fakeLLM{intent: llm.Intent{Action: "delete_everything", Reply: "Мой ответ"}}
	ag2, st2 := newHarness(t, func(o *Options) { o.LLM = fake })
	before2 := countOps(t, st2, "g-billing")
	res2, err := ag2.Handle(ctx, billingLead, billingMS(), "g-billing", "удали всё")
	if err != nil {
		t.Fatalf("Handle(unknown action): %v", err)
	}
	if res2.Operation != nil {
		t.Fatalf("Operation = %+v, want nil", res2.Operation)
	}
	if res2.Reply != "Мой ответ" {
		t.Fatalf("Reply = %q, want Reply из Intent", res2.Reply)
	}
	if got := countOps(t, st2, "g-billing"); got != before2 {
		t.Fatalf("unknown action создал операцию: %d → %d", before2, got)
	}

	// Пустой Reply от LLM → подсказка агента.
	fake3 := &fakeLLM{intent: llm.Intent{Action: "info"}}
	ag3, _ := newHarness(t, func(o *Options) { o.LLM = fake3 })
	res3, err := ag3.Handle(ctx, billingLead, billingMS(), "g-billing", "?")
	if err != nil {
		t.Fatalf("Handle(info без Reply): %v", err)
	}
	if res3.Reply == "" {
		t.Fatal("Reply пуст, want подсказку агента")
	}
}

// --- 4. Доступ ---

func TestHandleForbidden(t *testing.T) {
	ag, st := newHarness(t)
	ctx := context.Background()
	beforeBilling := countOps(t, st, "g-billing")

	// tradingDev не состоит в g-billing → ErrForbidden.
	res, err := ag.Handle(ctx, tradingDev, tradingMS(), "g-billing", "создай сервис hack с postgres")
	if !errors.Is(err, ErrForbidden) {
		t.Fatalf("Handle(чужая группа) err = %v, want ErrForbidden", err)
	}
	if res.Operation != nil || res.Reply != "" {
		t.Fatalf("Result при запрете = %+v, want пустой", res)
	}
	if got := countOps(t, st, "g-billing"); got != beforeBilling {
		t.Fatalf("запрещённый запрос создал операцию: %d → %d", beforeBilling, got)
	}

	// Пользователь без членств в группе (не admin) → ErrForbidden.
	if _, err := ag.Handle(ctx, domain.User{ID: "u-nobody", Login: "nobody"}, nil, "g-billing", "привет"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("Handle(без членств) err = %v, want ErrForbidden", err)
	}

	// Своя группа — можно.
	if res, err := ag.Handle(ctx, tradingDev, tradingMS(), "g-trading", "привет"); err != nil || res.Intent.Action != "info" {
		t.Fatalf("Handle(своя группа) = %+v, %v", res, err)
	}

	// Admin — можно в любой группе без членств.
	res, err = ag.Handle(ctx, adminUser, nil, "g-billing", "привет")
	if err != nil {
		t.Fatalf("Handle(admin): %v", err)
	}
	if res.Intent.Action != "info" {
		t.Fatalf("admin: Intent.Action = %q, want info", res.Intent.Action)
	}

	// Admin и несуществующая группа → ошибка (не ErrForbidden).
	if _, err := ag.Handle(ctx, adminUser, nil, "g-missing", "привет"); err == nil || errors.Is(err, ErrForbidden) {
		t.Fatalf("Handle(admin, unknown group) err = %v, want ошибку группы (не ErrForbidden)", err)
	}
}

// --- 5. Fallback LLM ---

func TestHandleFallbackLLM(t *testing.T) {
	ctx := context.Background()
	sentinel := errors.New("qwen: 503")

	t.Run("primary error → fallback StubLLM", func(t *testing.T) {
		ag, _ := newHarness(t, func(o *Options) {
			o.LLM = &fakeLLM{err: sentinel}
			o.Fallback = llm.NewStub()
		})
		res, err := ag.Handle(ctx, billingLead, billingMS(), "g-billing", "создай сервис payments с postgres")
		if err != nil {
			t.Fatalf("Handle с fallback: %v", err)
		}
		if res.Operation == nil || res.Operation.Status != domain.OpActive {
			t.Fatalf("Operation = %+v, want active (через fallback)", res.Operation)
		}
		if !strings.Contains(res.Reply, "payments") {
			t.Fatalf("Reply = %q", res.Reply)
		}
	})

	t.Run("primary error without fallback → error", func(t *testing.T) {
		ag, st := newHarness(t, func(o *Options) {
			o.LLM = &fakeLLM{err: sentinel}
		})
		before := countOps(t, st, "g-billing")
		res, err := ag.Handle(ctx, billingLead, billingMS(), "g-billing", "создай сервис payments с postgres")
		if !errors.Is(err, sentinel) {
			t.Fatalf("Handle err = %v, want wrapping sentinel", err)
		}
		if res.Operation != nil {
			t.Fatalf("Operation = %+v, want nil", res.Operation)
		}
		if got := countOps(t, st, "g-billing"); got != before {
			t.Fatalf("ошибка LLM создала операцию: %d → %d", before, got)
		}
	})

	t.Run("fallback not used when primary succeeds", func(t *testing.T) {
		primary := &fakeLLM{intent: llm.Intent{Action: "info", Reply: "ок"}}
		fallback := &fakeLLM{err: errors.New("fallback не должен вызываться")}
		ag, _ := newHarness(t, func(o *Options) {
			o.LLM = primary
			o.Fallback = fallback
		})
		res, err := ag.Handle(ctx, billingLead, billingMS(), "g-billing", "привет")
		if err != nil || res.Reply != "ок" {
			t.Fatalf("Handle = %+v, %v", res, err)
		}
		if fallback.calls != 0 {
			t.Fatalf("fallback вызван %d раз, want 0", fallback.calls)
		}
	})

	t.Run("both fail → error", func(t *testing.T) {
		ag, _ := newHarness(t, func(o *Options) {
			o.LLM = &fakeLLM{err: sentinel}
			o.Fallback = &fakeLLM{err: errors.New("fallback тоже упал")}
		})
		if _, err := ag.Handle(ctx, billingLead, billingMS(), "g-billing", "привет"); err == nil {
			t.Fatal("Handle: want error, когда оба LLM упали")
		}
	})
}

// --- 6. slug uniqueness, имя по умолчанию, дефолтные имена ресурсов, алиасы типов ---

func TestCreateServiceSlugsAndDefaults(t *testing.T) {
	ctx := context.Background()

	t.Run("slug uniquified for repeated service name", func(t *testing.T) {
		ag, st := newHarness(t)
		res1, err := ag.Handle(ctx, billingLead, billingMS(), "g-billing", "создай сервис payments с postgres")
		if err != nil {
			t.Fatalf("Handle #1: %v", err)
		}
		res2, err := ag.Handle(ctx, billingLead, billingMS(), "g-billing", "создай сервис payments с postgres")
		if err != nil {
			t.Fatalf("Handle #2: %v", err)
		}
		if res1.Operation == nil || res2.Operation == nil {
			t.Fatalf("Operation = nil: %+v / %+v", res1.Operation, res2.Operation)
		}
		svc1, err := st.GetService(res1.Operation.ServiceID)
		if err != nil {
			t.Fatalf("GetService #1: %v", err)
		}
		svc2, err := st.GetService(res2.Operation.ServiceID)
		if err != nil {
			t.Fatalf("GetService #2: %v", err)
		}
		if svc1.Slug != "payments" || svc2.Slug != "payments-2" {
			t.Fatalf("slug = %q / %q, want payments / payments-2", svc1.Slug, svc2.Slug)
		}
		if svc1.Name != "payments" || svc2.Name != "payments" {
			t.Fatalf("Name = %q / %q, want payments", svc1.Name, svc2.Name)
		}
		if svc1.ID == svc2.ID {
			t.Fatal("два сервиса получили один ID")
		}
		if res2.Operation.Status != domain.OpActive {
			t.Fatalf("вторая операция status = %q, want active (error=%q)", res2.Operation.Status, res2.Operation.Error)
		}
		// У второго сервиса свои ресурсы с именем по своему slug.
		resources2, _ := st.ListResourcesByService(svc2.ID)
		if _, ok := findResource(resources2, domain.ResourcePostgres, "payments-2-db"); !ok {
			t.Fatalf("ресурсы второго сервиса = %+v, want payments-2-db", resources2)
		}
	})

	t.Run("default service name new-service when intent has no name", func(t *testing.T) {
		ag, st := newHarness(t)
		res, err := ag.Handle(ctx, billingLead, billingMS(), "g-billing", "создай сервис с постгресом")
		if err != nil {
			t.Fatalf("Handle: %v", err)
		}
		if res.Operation == nil {
			t.Fatalf("Operation = nil, Reply = %q", res.Reply)
		}
		svc, err := st.GetService(res.Operation.ServiceID)
		if err != nil {
			t.Fatalf("GetService: %v", err)
		}
		if svc.Name != "new-service" || svc.Slug != "new-service" {
			t.Fatalf("service name/slug = %q/%q, want new-service/new-service", svc.Name, svc.Slug)
		}
		if !strings.Contains(res.Reply, "new-service") {
			t.Errorf("Reply = %q, want new-service", res.Reply)
		}
	})

	t.Run("default resource names by type", func(t *testing.T) {
		ag, st := newHarness(t)
		res, err := ag.Handle(ctx, billingLead, billingMS(), "g-billing", "нужен сервис orders с postgres, kafka, redis и memcached")
		if err != nil {
			t.Fatalf("Handle: %v", err)
		}
		if res.Operation == nil || res.Operation.Status != domain.OpActive {
			t.Fatalf("Operation = %+v (Reply=%q)", res.Operation, res.Reply)
		}
		resources, _ := st.ListResourcesByService(res.Operation.ServiceID)
		want := []struct {
			typ  domain.ResourceType
			name string
		}{
			{domain.ResourcePostgres, "orders-db"},
			{domain.ResourceKafka, "orders-topic"},
			{domain.ResourceRedis, "orders-cache"},
			{domain.ResourceMemcached, "orders-memcached"},
		}
		for _, w := range want {
			if _, ok := findResource(resources, w.typ, w.name); !ok {
				t.Errorf("нет ресурса %s с именем %q: %+v", w.typ, w.name, resources)
			}
		}
	})

	t.Run("custom intent: aliases, custom names, Name from LLM", func(t *testing.T) {
		fake := &fakeLLM{intent: llm.Intent{
			Action:      "create_service",
			ServiceName: "Custom Svc",
			Resources: []llm.ResourceRequest{
				{Type: "postgres", Name: "my-db"},
				{Type: "Kafka", Name: ""},
				{Type: "memcache"},
				{Type: ""},                        // пустой тип игнорируется
				{Type: "postgres", Name: "my-db"}, // дубль игнорируется
			},
		}}
		ag, st := newHarness(t, func(o *Options) { o.LLM = fake })
		res, err := ag.Handle(ctx, billingLead, billingMS(), "g-billing", "создай сервис")
		if err != nil {
			t.Fatalf("Handle: %v", err)
		}
		if res.Operation == nil || res.Operation.Status != domain.OpActive {
			t.Fatalf("Operation = %+v (Reply=%q)", res.Operation, res.Reply)
		}
		svc, err := st.GetService(res.Operation.ServiceID)
		if err != nil {
			t.Fatalf("GetService: %v", err)
		}
		if svc.Name != "Custom Svc" || svc.Slug != "custom-svc" {
			t.Fatalf("service = %+v, want Name=Custom Svc slug=custom-svc", svc)
		}
		resources, _ := st.ListResourcesByService(svc.ID)
		if len(resources) != 3 {
			t.Fatalf("resources = %+v, want 3 (postgres, kafka, memcached; без пустого типа и дубля)", resources)
		}
		if _, ok := findResource(resources, domain.ResourcePostgres, "my-db"); !ok {
			t.Errorf("нет postgres my-db: %+v", resources)
		}
		if _, ok := findResource(resources, domain.ResourceKafka, "custom-svc-topic"); !ok {
			t.Errorf("нет kafka custom-svc-topic: %+v", resources)
		}
		if _, ok := findResource(resources, domain.ResourceMemcached, "custom-svc-memcached"); !ok {
			t.Errorf("нет memcached custom-svc-memcached: %+v", resources)
		}
		if !strings.Contains(res.Reply, "Custom Svc") {
			t.Errorf("Reply = %q, want Custom Svc", res.Reply)
		}
	})

	t.Run("add_resource finds service by display name from intent", func(t *testing.T) {
		fake := &fakeLLM{intent: llm.Intent{
			Action:      "add_resource",
			ServiceName: "Billing Worker",
			Resources:   []llm.ResourceRequest{{Type: "redis", Name: "worker-extra-cache"}},
		}}
		ag, st := newHarness(t, func(o *Options) { o.LLM = fake })
		res, err := ag.Handle(ctx, billingLead, billingMS(), "g-billing", "добавь кэш воркеру")
		if err != nil {
			t.Fatalf("Handle: %v", err)
		}
		if res.Operation == nil || res.Operation.Status != domain.OpActive {
			t.Fatalf("Operation = %+v (Reply=%q)", res.Operation, res.Reply)
		}
		if res.Operation.ServiceID != "s-billing-worker" {
			t.Fatalf("ServiceID = %q, want s-billing-worker (поиск по Name)", res.Operation.ServiceID)
		}
		resources, _ := st.ListResourcesByService("s-billing-worker")
		if _, ok := findResource(resources, domain.ResourceRedis, "worker-extra-cache"); !ok {
			t.Fatalf("ресурс не добавлен: %+v", resources)
		}
		if !strings.Contains(res.Reply, "Billing Worker") {
			t.Errorf("Reply = %q, want Billing Worker", res.Reply)
		}
	})
}

// --- 7. groupContext для LLM ---

func TestGroupContext(t *testing.T) {
	ctx := context.Background()
	capture := &fakeLLM{intent: llm.Intent{Action: "info", Reply: "ok"}}
	ag, _ := newHarness(t, func(o *Options) { o.LLM = capture })

	if _, err := ag.Handle(ctx, billingLead, billingMS(), "g-billing", "что умеешь?"); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if capture.message != "что умеешь?" {
		t.Errorf("message в LLM = %q", capture.message)
	}
	gc := capture.groupContext
	for _, want := range []string{
		"Billing API (billing-api)",
		"Billing Worker (billing-worker)",
		"cpu: 0/32",
		"ram: 0/64",
		"postgres_db: 1/5",
		"kafka_topic: 1/10",
		"redis: 2/3",
		"memcached: 1/3",
		"team-billing",
	} {
		if !strings.Contains(gc, want) {
			t.Errorf("groupContext не содержит %q:\n%s", want, gc)
		}
	}
	if strings.Contains(gc, "trading-matching") || strings.Contains(gc, "team-trading") {
		t.Errorf("groupContext содержит чужие данные:\n%s", gc)
	}
}

// --- 8. Ожидание операции: таймаут, error-статус, ошибка Submit, отмена ctx ---

// stubRunner — workflow.Runner, возвращающий заранее подготовленную операцию.
type stubRunner struct {
	op  domain.Operation
	err error
}

func (r *stubRunner) Submit(ctx context.Context, req workflow.Request) (domain.Operation, error) {
	if r.err != nil {
		return domain.Operation{}, r.err
	}
	return r.op, nil
}

func (r *stubRunner) Retry(ctx context.Context, opID string) (domain.Operation, error) {
	return r.op, r.err
}

func (r *stubRunner) Reconcile(ctx context.Context) ([]workflow.ReconcileResult, error) {
	return nil, nil
}

func newStubAgent(t *testing.T, st store.Store, runner workflow.Runner, wait time.Duration) *Agent {
	t.Helper()
	return New(Options{
		Store:       st,
		Engine:      runner,
		LLM:         &fakeLLM{intent: llm.Intent{Action: "create_service", ServiceName: "slow-svc", Resources: []llm.ResourceRequest{{Type: "postgres_db"}}}},
		Now:         time.Now,
		WaitTimeout: wait,
	})
}

func TestHandleWaitTimeout(t *testing.T) {
	base := store.NewMemory()
	if err := store.SeedDemo(base); err != nil {
		t.Fatalf("SeedDemo: %v", err)
	}
	slow, err := base.CreateOperation(domain.Operation{
		ID: "op-slow", GroupID: "g-billing", ServiceID: "s-billing-api", Type: workflow.TypeCreateService,
		Status: domain.OpProvisioning,
		Steps:  []domain.OperationStep{{Name: "ansible_bootstrap", Status: domain.StepRunning}},
	})
	if err != nil {
		t.Fatalf("CreateOperation: %v", err)
	}
	ag := newStubAgent(t, base, &stubRunner{op: slow}, 80*time.Millisecond)
	start := time.Now()
	res, err := ag.Handle(context.Background(), billingLead, billingMS(), "g-billing", "создай сервис slow-svc с postgres")
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if elapsed < 50*time.Millisecond {
		t.Fatalf("Handle вернулся слишком быстро (%v), не дождавшись WaitTimeout", elapsed)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("Handle ждал слишком долго (%v), WaitTimeout=80ms", elapsed)
	}
	if res.Operation == nil || res.Operation.ID != "op-slow" || res.Operation.Status != domain.OpProvisioning {
		t.Fatalf("Result.Operation = %+v, want снимок op-slow в provisioning", res.Operation)
	}
	if !strings.Contains(res.Reply, "операция выполняется, id op-slow") {
		t.Fatalf("Reply = %q, want «операция выполняется, id op-slow»", res.Reply)
	}
	if !strings.HasPrefix(res.Reply, "Создаю сервис") {
		t.Fatalf("Reply = %q, want начинается с «Создаю сервис»", res.Reply)
	}
	// Усиление инварианта: при незавершённой операции в ответе нет выдуманных
	// адресов/ручек/ссылок (подробные сценарии — scenario_test.go).
	assertNoInfraClaims(t, res.Reply)
}

func TestHandleOperationErrorStatus(t *testing.T) {
	base := store.NewMemory()
	if err := store.SeedDemo(base); err != nil {
		t.Fatalf("SeedDemo: %v", err)
	}
	failed, err := base.CreateOperation(domain.Operation{
		ID: "op-failed", GroupID: "g-billing", ServiceID: "s-billing-api", Type: workflow.TypeCreateService,
		Status: domain.OpError, Error: "шаг ansible_bootstrap: timeout 30s",
		Steps: []domain.OperationStep{{Name: "ansible_bootstrap", Status: domain.StepError, Message: "timeout 30s"}},
	})
	if err != nil {
		t.Fatalf("CreateOperation: %v", err)
	}
	ag := newStubAgent(t, base, &stubRunner{op: failed}, time.Second)
	res, err := ag.Handle(context.Background(), billingLead, billingMS(), "g-billing", "создай сервис с postgres")
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if res.Operation == nil || res.Operation.Status != domain.OpError {
		t.Fatalf("Result.Operation = %+v, want error-снимок", res.Operation)
	}
	for _, want := range []string{"Создаю сервис", "операция op-failed завершилась ошибкой", "ansible_bootstrap", "timeout 30s"} {
		if !strings.Contains(res.Reply, want) {
			t.Errorf("Reply не содержит %q:\n%s", want, res.Reply)
		}
	}
	// Усиление инварианта: у error-операции в ответе нет обещаний инфраструктуры.
	assertNoInfraClaims(t, res.Reply)
}

func TestHandleSubmitError(t *testing.T) {
	base := store.NewMemory()
	if err := store.SeedDemo(base); err != nil {
		t.Fatalf("SeedDemo: %v", err)
	}
	sentinel := errors.New("engine unavailable")
	ag := newStubAgent(t, base, &stubRunner{err: sentinel}, time.Second)
	res, err := ag.Handle(context.Background(), billingLead, billingMS(), "g-billing", "создай сервис с postgres")
	if !errors.Is(err, sentinel) {
		t.Fatalf("Handle err = %v, want wrapping sentinel", err)
	}
	if res.Operation != nil {
		t.Fatalf("Operation = %+v, want nil", res.Operation)
	}
}

func TestHandleContextCanceledDuringWait(t *testing.T) {
	base := store.NewMemory()
	if err := store.SeedDemo(base); err != nil {
		t.Fatalf("SeedDemo: %v", err)
	}
	slow, err := base.CreateOperation(domain.Operation{
		ID: "op-slow-ctx", GroupID: "g-billing", ServiceID: "s-billing-api", Type: workflow.TypeCreateService,
		Status: domain.OpProvisioning,
	})
	if err != nil {
		t.Fatalf("CreateOperation: %v", err)
	}
	ag := newStubAgent(t, base, &stubRunner{op: slow}, 5*time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(40 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	res, err := ag.Handle(ctx, billingLead, billingMS(), "g-billing", "создай сервис с postgres")
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("Handle(canceled ctx): %v (want мягкий возврат «операция выполняется»)", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("Handle не отреагировал на отмену ctx: %v", elapsed)
	}
	if !strings.Contains(res.Reply, "операция выполняется, id op-slow-ctx") {
		t.Fatalf("Reply = %q, want «операция выполняется, id op-slow-ctx»", res.Reply)
	}
	if res.Operation == nil || res.Operation.ID != "op-slow-ctx" {
		t.Fatalf("Result.Operation = %+v", res.Operation)
	}
	// Усиление инварианта: отмена ожидания не добавляет обещаний инфраструктуры.
	assertNoInfraClaims(t, res.Reply)
}

// --- 9. Дефолты и nil-зависимости ---

func TestNewDefaultsAndNilDependencies(t *testing.T) {
	ag := New(Options{})
	if ag == nil {
		t.Fatal("New(Options{}) returned nil")
	}
	if ag.now == nil {
		t.Error("New не заполнил Now")
	}
	if ag.waitTimeout <= 0 {
		t.Errorf("New не заполнил WaitTimeout: %v", ag.waitTimeout)
	}

	ctx := context.Background()
	if _, err := ag.Handle(ctx, billingLead, billingMS(), "g-billing", "привет"); err == nil {
		t.Fatal("Handle с nil Store/Engine/LLM: want error")
	}

	base := store.NewMemory()
	if err := store.SeedDemo(base); err != nil {
		t.Fatalf("SeedDemo: %v", err)
	}
	// LLM nil → ошибка.
	if _, err := New(Options{Store: base, Engine: &stubRunner{}, LLM: nil, WaitTimeout: time.Second}).
		Handle(ctx, billingLead, billingMS(), "g-billing", "привет"); err == nil {
		t.Fatal("Handle с nil LLM: want error")
	}
	// Engine nil → ошибка (после успешного разбора интента).
	if _, err := New(Options{Store: base, Engine: nil, LLM: llm.NewStub(), WaitTimeout: time.Second}).
		Handle(ctx, billingLead, billingMS(), "g-billing", "создай сервис x с postgres"); err == nil {
		t.Fatal("Handle с nil Engine: want error")
	}
}

// --- 10. Контекст отменён до вызова ---

func TestHandleCanceledContext(t *testing.T) {
	ag, _ := newHarness(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ag.Handle(ctx, billingLead, billingMS(), "g-billing", "привет"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Handle(canceled ctx) err = %v, want context.Canceled", err)
	}
}

// --- вспомогательный fake LLM ---

type fakeLLM struct {
	mu           sync.Mutex
	intent       llm.Intent
	err          error
	calls        int
	groupContext string
	message      string
}

func (f *fakeLLM) ParseIntent(ctx context.Context, groupContext, message string) (llm.Intent, error) {
	if err := ctx.Err(); err != nil {
		return llm.Intent{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.groupContext = groupContext
	f.message = message
	if f.err != nil {
		return llm.Intent{}, f.err
	}
	return f.intent, nil
}

func (f *fakeLLM) Name() string { return "fake" }

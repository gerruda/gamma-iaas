package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"sync"
	"testing"
	"time"

	"gamma-iaas/internal/domain"
	"gamma-iaas/internal/store"
)

// --- тестовые двойники ---

// fakeClock — управляемые часы для детерминированных проверок времени.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2025, 6, 1, 12, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// fakeAnsible — управляемый AnsibleRunner: первые failFirst вызовов падают.
type fakeAnsible struct {
	mu        sync.Mutex
	calls     int
	failFirst int
	err       error
	playbooks []string
	vars      []map[string]string
}

func (f *fakeAnsible) Run(ctx context.Context, playbook string, vars map[string]string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.playbooks = append(f.playbooks, playbook)
	f.vars = append(f.vars, maps.Clone(vars))
	if f.err != nil && f.calls <= f.failFirst {
		return "", f.err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return "PLAY RECAP: ok=1 changed=1 failed=0 (fake ansible)", nil
}

func (f *fakeAnsible) Calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func (f *fakeAnsible) Playbook(i int) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if i < 0 || i >= len(f.playbooks) {
		return ""
	}
	return f.playbooks[i]
}

func (f *fakeAnsible) Vars(i int) map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if i < 0 || i >= len(f.vars) {
		return nil
	}
	return maps.Clone(f.vars[i])
}

// spyStore оборачивает Store и считает вызовы создающих методов;
// умеет однократно ронять CreateDeploy (для проверки поздних сбоев).
type spyStore struct {
	store.Store

	mu                                                                sync.Mutex
	createService, createVM, createResource, createDeploy, allocateIP int
	failDeploy                                                        int
	deployErr                                                         error
	failResourceAt                                                    int // номер вызова CreateResource (с 1), который упадёт
	resourceErr                                                       error
}

func (s *spyStore) CreateService(svc domain.Service) (domain.Service, error) {
	s.mu.Lock()
	s.createService++
	s.mu.Unlock()
	return s.Store.CreateService(svc)
}

func (s *spyStore) CreateVM(vm domain.VM) (domain.VM, error) {
	s.mu.Lock()
	s.createVM++
	s.mu.Unlock()
	return s.Store.CreateVM(vm)
}

func (s *spyStore) CreateResource(r domain.Resource) (domain.Resource, error) {
	s.mu.Lock()
	s.createResource++
	fail := s.failResourceAt > 0 && s.createResource == s.failResourceAt
	err := s.resourceErr
	s.mu.Unlock()
	if fail {
		return domain.Resource{}, err
	}
	return s.Store.CreateResource(r)
}

func (s *spyStore) CreateDeploy(d domain.Deploy) (domain.Deploy, error) {
	s.mu.Lock()
	s.createDeploy++
	fail := s.failDeploy > 0
	if fail {
		s.failDeploy--
	}
	err := s.deployErr
	s.mu.Unlock()
	if fail {
		return domain.Deploy{}, err
	}
	return s.Store.CreateDeploy(d)
}

func (s *spyStore) AllocateIP(poolID, serviceID, operationID string) (domain.NetBoxAllocation, error) {
	s.mu.Lock()
	s.allocateIP++
	s.mu.Unlock()
	return s.Store.AllocateIP(poolID, serviceID, operationID)
}

// stats — счётчики создающих вызовов.
type spyStats struct {
	createService, createVM, createResource, createDeploy, allocateIP int
}

func (s *spyStore) stats() spyStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return spyStats{
		createService:  s.createService,
		createVM:       s.createVM,
		createResource: s.createResource,
		createDeploy:   s.createDeploy,
		allocateIP:     s.allocateIP,
	}
}

// --- harness ---

type harness struct {
	st    *spyStore
	eng   *Engine
	ans   *fakeAnsible
	clock *fakeClock
}

// newDemoHarness — движок на store.SeedDemo() с управляемыми часами и фейковым ansible.
func newDemoHarness(t *testing.T, tweak ...func(*Options)) *harness {
	t.Helper()
	base := store.NewMemory()
	if err := store.SeedDemo(base); err != nil {
		t.Fatalf("SeedDemo: %v", err)
	}
	return newHarness(t, base, tweak...)
}

// newHarness — движок на заданном хранилище (SeedDemo должен быть уже выполнен).
func newHarness(t *testing.T, base store.Store, tweak ...func(*Options)) *harness {
	t.Helper()
	spy := &spyStore{Store: base}
	clk := newFakeClock()
	ans := &fakeAnsible{}
	opts := Options{
		Store:      spy,
		Ansible:    ans,
		Now:        clk.Now,
		StuckAfter: time.Hour,
		RunTimeout: 5 * time.Second,
	}
	for _, fn := range tweak {
		fn(&opts)
	}
	eng := New(opts)
	if eng == nil {
		t.Fatal("New returned nil")
	}
	return &harness{st: spy, eng: eng, ans: ans, clock: clk}
}

// paymentsService — новый сервис для create_service сценариев (не из seed).
func paymentsService() *domain.Service {
	return &domain.Service{
		GroupID:     "g-billing",
		Name:        "Payments API",
		Slug:        "payments-api",
		Description: "Сервис платежей (workflow-тест)",
		RepoURL:     "https://gitlab.gamma.local/team-billing/payments-api.git",
		DocsURL:     "https://docs.gamma.local/iaas/services/payments-api",
		GrafanaURL:  "https://grafana.gamma.local/d/payments-api",
		EtcdPrefix:  "/gamma/services/payments-api/config/",
	}
}

// createRequest — типовой запрос create_service в группе g-billing.
// Квоты g-billing: postgres 1/5, redis 2/3 → +1 каждый проходит.
func createRequest(key string) Request {
	return Request{
		IdempotencyKey: key,
		GroupID:        "g-billing",
		UserID:         "u-lead-billing",
		Type:           TypeCreateService,
		Service:        paymentsService(),
		Resources: []ResourceSpec{
			{Type: domain.ResourcePostgres, Name: "payments-db", Params: map[string]any{"size": "5Gi", "version": "16"}},
			{Type: domain.ResourceRedis, Name: "payments-cache", Params: map[string]any{"size": "64Mi"}},
		},
	}
}

// decodeReq — достаёт Request из Operation.Params["request"].
func decodeReq(t *testing.T, op domain.Operation) Request {
	t.Helper()
	raw, ok := op.Params["request"].(string)
	if !ok {
		t.Fatalf("op.Params[\"request\"] = %#v, want JSON-строку", op.Params["request"])
	}
	var req Request
	if err := json.Unmarshal([]byte(raw), &req); err != nil {
		t.Fatalf("unmarshal Request: %v", err)
	}
	return req
}

// waitTerminal — ждёт терминального статуса операции (active/error/deleted).
func waitTerminal(t *testing.T, st store.Store, opID string) domain.Operation {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		op, err := st.GetOperation(opID)
		if err != nil {
			t.Fatalf("GetOperation(%s): %v", opID, err)
		}
		switch op.Status {
		case domain.OpActive, domain.OpError, domain.OpDeleted:
			return op
		}
		if time.Now().After(deadline) {
			t.Fatalf("операция %s не завершилась за 5s (status=%q)", opID, op.Status)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func stepOf(t *testing.T, op domain.Operation, name string) domain.OperationStep {
	t.Helper()
	for _, s := range op.Steps {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("шаг %q не найден в операции %s", name, op.ID)
	return domain.OperationStep{}
}

func stepNames(op domain.Operation) []string {
	out := make([]string, 0, len(op.Steps))
	for _, s := range op.Steps {
		out = append(out, s.Name)
	}
	return out
}

func allStepsDone(t *testing.T, op domain.Operation) {
	t.Helper()
	for _, s := range op.Steps {
		if s.Status != domain.StepDone {
			t.Errorf("шаг %s: статус %q, want done (message=%q)", s.Name, s.Status, s.Message)
		}
		if s.Message == "" {
			t.Errorf("шаг %s: пустое message", s.Name)
		}
		if s.StartedAt.IsZero() || s.FinishedAt.IsZero() {
			t.Errorf("шаг %s: не заполнены StartedAt/FinishedAt", s.Name)
		}
	}
}

// allocsByService — аллокации NetBox, принадлежащие сервису.
func allocsByService(t *testing.T, st store.Store, serviceID string) []domain.NetBoxAllocation {
	t.Helper()
	all, err := st.ListNetBoxAllocations()
	if err != nil {
		t.Fatalf("ListNetBoxAllocations: %v", err)
	}
	var out []domain.NetBoxAllocation
	for _, a := range all {
		if a.ServiceID == serviceID {
			out = append(out, a)
		}
	}
	return out
}

// findAudit — ищет записи аудита по action и target.
func findAudit(t *testing.T, st store.Store, groupID, action, target string) []domain.AuditLog {
	t.Helper()
	list, err := st.ListAudit(groupID)
	if err != nil {
		t.Fatalf("ListAudit: %v", err)
	}
	var out []domain.AuditLog
	for _, a := range list {
		if a.Action == action && a.Target == target {
			out = append(out, a)
		}
	}
	return out
}

func containsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

// --- 1. Happy path create_service ---

func TestCreateServiceHappyPath(t *testing.T) {
	h := newDemoHarness(t)
	ctx := context.Background()

	req := createRequest("create-payments-1")
	callerSvc := req.Service // проверяем, что движок не мутирует Service вызывающего
	op, err := h.eng.Create(ctx, req)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if op.Status != domain.OpPending {
		t.Fatalf("Create status = %q, want pending", op.Status)
	}
	if op.Type != TypeCreateService || op.GroupID != "g-billing" || op.IdempotencyKey != "create-payments-1" {
		t.Fatalf("Create op = %+v", op)
	}
	if op.ServiceID == "" {
		t.Fatal("Create did not assign operation ServiceID")
	}
	if callerSvc.ID != "" {
		t.Fatalf("Create mutated caller's Service.ID = %q", callerSvc.ID)
	}
	wantSteps := []string{"create_service", "check_quota", "netbox_allocate_ip", "create_vm", "ansible_bootstrap", "gitlab_deploy", "provision_resources", "finalize"}
	if got := stepNames(op); !equalStrings(got, wantSteps) {
		t.Fatalf("steps = %v, want %v", got, wantSteps)
	}
	for _, st := range op.Steps {
		if st.Status != domain.StepPending {
			t.Errorf("новый шаг %s: статус %q, want pending", st.Name, st.Status)
		}
	}
	// Params["request"] — JSON-строка исходного запроса.
	storedReq := decodeReq(t, op)
	if storedReq.Service == nil || storedReq.Service.ID != op.ServiceID || storedReq.Service.Slug != "payments-api" {
		t.Fatalf("stored request service = %+v, op.ServiceID = %s", storedReq.Service, op.ServiceID)
	}
	if storedReq.Type != TypeCreateService || storedReq.GroupID != "g-billing" || storedReq.UserID != "u-lead-billing" ||
		storedReq.IdempotencyKey != "create-payments-1" || len(storedReq.Resources) != 2 {
		t.Fatalf("stored request = %+v", storedReq)
	}

	if err := h.eng.Run(ctx, op.ID); err != nil {
		t.Fatalf("Run: %v", err)
	}
	done, err := h.st.GetOperation(op.ID)
	if err != nil {
		t.Fatalf("GetOperation: %v", err)
	}
	if done.Status != domain.OpActive {
		t.Fatalf("status = %q, want active (error=%q)", done.Status, done.Error)
	}
	if done.Error != "" {
		t.Fatalf("Error = %q, want empty", done.Error)
	}
	allStepsDone(t, done)

	// Сервис создан и активен.
	svc, err := h.st.GetService(op.ServiceID)
	if err != nil {
		t.Fatalf("сервис не создан: %v", err)
	}
	if svc.Slug != "payments-api" || svc.GroupID != "g-billing" || svc.Name != "Payments API" {
		t.Fatalf("service = %+v", svc)
	}
	if svc.Status != domain.ServiceActive {
		t.Fatalf("service status = %q, want active", svc.Status)
	}
	if svc.RepoURL != callerSvc.RepoURL || svc.DocsURL != callerSvc.DocsURL || svc.GrafanaURL != callerSvc.GrafanaURL || svc.EtcdPrefix != callerSvc.EtcdPrefix {
		t.Fatalf("service fields lost: %+v", svc)
	}
	if svc.CreatedAt.IsZero() || !svc.CreatedAt.Equal(h.clock.Now()) {
		t.Fatalf("service CreatedAt = %v, want %v", svc.CreatedAt, h.clock.Now())
	}
	if h.st.stats().createService != 1 {
		t.Fatalf("CreateService calls = %d, want 1", h.st.stats().createService)
	}

	// VM и IP-аллокация.
	vms, err := h.st.ListVMsByService(op.ServiceID)
	if err != nil || len(vms) != 1 {
		t.Fatalf("ListVMsByService = %+v, %v, want 1 VM", vms, err)
	}
	vm := vms[0]
	if vm.OperationID != op.ID || vm.ServiceID != op.ServiceID || vm.Name != "payments-api-vm" {
		t.Fatalf("VM = %+v", vm)
	}
	if vm.Provider != "vx-mock" || vm.Status != "running" || vm.CPU != 2 || vm.RAM != 4 {
		t.Fatalf("VM defaults = %+v, want provider vx-mock, running, 2/4", vm)
	}
	if vm.IP == "" || !strings.HasPrefix(vm.IP, "10.10.0.") {
		t.Fatalf("VM IP = %q, want адрес из пула 10.10.0.0/24", vm.IP)
	}
	allocs := allocsByService(t, h.st, op.ServiceID)
	if len(allocs) != 1 || allocs[0].IP != vm.IP || allocs[0].OperationID != op.ID {
		t.Fatalf("аллокации сервиса = %+v, want одну на IP VM", allocs)
	}
	if done.Result["ip"] != vm.IP || done.Result["address"] != "http://"+vm.IP+":8080" {
		t.Fatalf("Result ip/address = %v / %v", done.Result["ip"], done.Result["address"])
	}
	if done.Result["vm_id"] != vm.ID || done.Result["alloc_id"] != allocs[0].ID {
		t.Fatalf("Result vm_id/alloc_id = %v / %v", done.Result["vm_id"], done.Result["alloc_id"])
	}

	// Деплой.
	deps, err := h.st.ListDeploysByService(op.ServiceID)
	if err != nil || len(deps) != 1 {
		t.Fatalf("ListDeploysByService = %+v, %v, want 1 deploy", deps, err)
	}
	dep := deps[0]
	if dep.Status != "success" || dep.RepoURL != callerSvc.RepoURL || dep.Branch != "main" || len(dep.CommitSHA) != 40 || dep.Log == "" {
		t.Fatalf("deploy = %+v", dep)
	}
	if done.Result["deploy_id"] != dep.ID {
		t.Fatalf("Result deploy_id = %v, want %s", done.Result["deploy_id"], dep.ID)
	}

	// Ресурсы: типы, имена, параметры, группа.
	resources, err := h.st.ListResourcesByService(op.ServiceID)
	if err != nil || len(resources) != 2 {
		t.Fatalf("ListResourcesByService = %+v, %v, want 2 resources", resources, err)
	}
	byName := map[string]domain.Resource{}
	for _, r := range resources {
		byName[r.Name] = r
		if r.GroupID != "g-billing" || r.ServiceID != op.ServiceID || r.Status != "active" {
			t.Errorf("resource %+v: неверные service/group/status", r)
		}
	}
	db, ok := byName["payments-db"]
	if !ok || db.Type != domain.ResourcePostgres || db.Params["size"] != "5Gi" || db.Params["version"] != "16" {
		t.Fatalf("postgres resource = %+v (ok=%v)", db, ok)
	}
	cache, ok := byName["payments-cache"]
	if !ok || cache.Type != domain.ResourceRedis || cache.Params["size"] != "64Mi" {
		t.Fatalf("redis resource = %+v (ok=%v)", cache, ok)
	}
	ids := done.Result["resource_ids"].([]string)
	if len(ids) != 2 || !containsString(ids, db.ID) || !containsString(ids, cache.ID) {
		t.Fatalf("Result resource_ids = %v, want [%s %s]", ids, db.ID, cache.ID)
	}

	// Отчёт finalize: address/endpoints/links/message.
	if got := done.Result["endpoints"].([]string); !equalStrings(got, []string{"http://" + vm.IP + ":8080", "grpc://" + vm.IP + ":50051"}) {
		t.Fatalf("endpoints = %v", got)
	}
	links := done.Result["links"].([]string)
	if len(links) != 2 || !containsString(links, callerSvc.DocsURL) || !containsString(links, callerSvc.GrafanaURL) {
		t.Fatalf("links = %v, want docs+grafana", links)
	}
	msg, _ := done.Result["message"].(string)
	if !strings.Contains(msg, "Виртуалка поднялась") || !strings.Contains(msg, vm.IP) ||
		!strings.Contains(msg, "http://"+vm.IP+":8080") || !strings.Contains(msg, "grpc://"+vm.IP+":50051") {
		t.Fatalf("message = %q", msg)
	}

	// Ansible получил переменные.
	if h.ans.Calls() != 1 {
		t.Fatalf("ansible calls = %d, want 1", h.ans.Calls())
	}
	if h.ans.Playbook(0) != DefaultPlaybook {
		t.Fatalf("playbook = %q, want %q", h.ans.Playbook(0), DefaultPlaybook)
	}
	vars := h.ans.Vars(0)
	wantVars := map[string]string{"service": "payments-api", "ip": vm.IP, "service_ip": vm.IP, "cpu": "2", "ram": "4", "operation_id": op.ID}
	for k, want := range wantVars {
		if vars[k] != want {
			t.Errorf("ansible vars[%q] = %q, want %q (all=%v)", k, vars[k], want, vars)
		}
	}

	// Аудит завершения.
	if logs := findAudit(t, h.st, "g-billing", "operation.completed", op.ID); len(logs) != 1 {
		t.Fatalf("audit operation.completed = %+v, want 1 запись", logs)
	} else if logs[0].UserID != "u-lead-billing" || logs[0].Detail == "" || logs[0].TS.IsZero() {
		t.Fatalf("audit entry = %+v", logs[0])
	}

	// Повторный Run активной операции — no-op, без дублей.
	before := h.st.stats()
	if err := h.eng.Run(ctx, op.ID); err != nil {
		t.Fatalf("повторный Run(active): %v", err)
	}
	if after := h.st.stats(); after != before {
		t.Fatalf("повторный Run(active) создал дубли: %+v → %+v", before, after)
	}
	if h.ans.Calls() != 1 {
		t.Fatalf("повторный Run(active) перезапустил ansible: calls=%d", h.ans.Calls())
	}
}

// --- 2. Идемпотентность ---

func TestSubmitIdempotency(t *testing.T) {
	h := newDemoHarness(t)
	ctx := context.Background()
	st := h.st

	// Два Submit с одним ключом → одна операция.
	op1, err := h.eng.Submit(ctx, createRequest("idem-key-1"))
	if err != nil {
		t.Fatalf("Submit #1: %v", err)
	}
	op2, err := h.eng.Submit(ctx, createRequest("idem-key-1"))
	if err != nil {
		t.Fatalf("Submit #2: %v", err)
	}
	if op1.ID == "" || op1.ID != op2.ID {
		t.Fatalf("Submit вернул разные операции для одного ключа: %q vs %q", op1.ID, op2.ID)
	}
	byKey, err := st.GetOperationByIdempotencyKey("idem-key-1")
	if err != nil || byKey.ID != op1.ID {
		t.Fatalf("GetOperationByIdempotencyKey = %+v, %v", byKey, err)
	}
	sameKey, err := st.ListOperationsByGroup("g-billing")
	if err != nil {
		t.Fatalf("ListOperationsByGroup: %v", err)
	}
	count := 0
	for _, o := range sameKey {
		if o.ServiceID == op1.ServiceID {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("операций для сервиса %s = %d, want 1 (дубликат по ключу)", op1.ServiceID, count)
	}

	active := waitTerminal(t, st, op1.ID)
	if active.Status != domain.OpActive {
		t.Fatalf("после Submit статус = %q, want active (error=%q)", active.Status, active.Error)
	}
	allStepsDone(t, active)

	// Никаких дублей: одна VM, два ресурса, один деплой, один вызов ansible.
	if stats := h.st.stats(); stats.createVM != 1 || stats.createResource != 2 || stats.createDeploy != 1 || stats.allocateIP != 1 {
		t.Fatalf("stats = %+v, want createVM=1 createResource=2 createDeploy=1 allocateIP=1", stats)
	}
	if h.ans.Calls() != 1 {
		t.Fatalf("ansible calls = %d, want 1", h.ans.Calls())
	}
	vms, _ := st.ListVMsByService(op1.ServiceID)
	if len(vms) != 1 {
		t.Fatalf("VMs = %d, want 1", len(vms))
	}
	res, _ := st.ListResourcesByService(op1.ServiceID)
	if len(res) != 2 {
		t.Fatalf("resources = %d, want 2", len(res))
	}
	deps, _ := st.ListDeploysByService(op1.ServiceID)
	if len(deps) != 1 {
		t.Fatalf("deploys = %d, want 1", len(deps))
	}

	// Повторный Run активной операции не дублирует.
	before := h.st.stats()
	if err := h.eng.Run(ctx, op1.ID); err != nil {
		t.Fatalf("Run(active): %v", err)
	}
	if after := h.st.stats(); after != before {
		t.Fatalf("Run(active) изменил счётчики: %+v → %+v", before, after)
	}

	// Submit после завершения возвращает ту же активную операцию, не перезапуская её.
	op3, err := h.eng.Submit(ctx, createRequest("idem-key-1"))
	if err != nil {
		t.Fatalf("Submit #3: %v", err)
	}
	if op3.ID != op1.ID || op3.Status != domain.OpActive {
		t.Fatalf("Submit #3 = %+v, want ту же active-операцию", op3)
	}
	if after := h.st.stats(); after != before {
		t.Fatalf("Submit #3 создал дубли: %+v → %+v", before, after)
	}

	// Пустой ключ → генерируется уникальный; две операции не конфликтуют.
	opA, err := h.eng.Create(ctx, createRequest(""))
	if err != nil {
		t.Fatalf("Create(empty key #1): %v", err)
	}
	opB, err := h.eng.Create(ctx, createRequest(""))
	if err != nil {
		t.Fatalf("Create(empty key #2): %v", err)
	}
	if opA.ID == opB.ID {
		t.Fatalf("две операции с пустым ключом получили один ID %s", opA.ID)
	}
	if opA.IdempotencyKey == "" || opB.IdempotencyKey == "" || opA.IdempotencyKey == opB.IdempotencyKey {
		t.Fatalf("сгенерированные ключи: %q и %q, want непустые и различные", opA.IdempotencyKey, opB.IdempotencyKey)
	}
	for _, op := range []domain.Operation{opA, opB} {
		got, err := st.GetOperationByIdempotencyKey(op.IdempotencyKey)
		if err != nil || got.ID != op.ID {
			t.Fatalf("GetOperationByIdempotencyKey(%q) = %+v, %v, want %s", op.IdempotencyKey, got, err, op.ID)
		}
		if op.Status != domain.OpPending {
			t.Fatalf("Create должен возвращать pending без запуска, got %q", op.Status)
		}
	}
	// Create без запуска не создаёт артефактов.
	if after := h.st.stats(); after.createVM != 1 || after.createDeploy != 1 {
		t.Fatalf("Create без Run создал артефакты: %+v", after)
	}
}

// --- 3. add_resource happy path ---

func TestAddResourceHappyPath(t *testing.T) {
	h := newDemoHarness(t)
	ctx := context.Background()
	st := h.st

	before, _ := st.ListResourcesByService("s-billing-api")
	if len(before) != 3 {
		t.Fatalf("в seed у s-billing-api %d ресурсов, want 3", len(before))
	}

	req := Request{
		IdempotencyKey: "add-mc-1",
		GroupID:        "g-billing",
		UserID:         "u-lead-billing",
		Type:           TypeAddResource,
		ServiceID:      "s-billing-api",
		Resources: []ResourceSpec{
			{Type: domain.ResourceMemcached, Name: "billing-api-extra-cache", Params: map[string]any{"size": "128Mi"}},
		},
	}
	op, err := h.eng.Submit(ctx, req)
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if op.Type != TypeAddResource || op.ServiceID != "s-billing-api" || op.GroupID != "g-billing" {
		t.Fatalf("Create op = %+v", op)
	}
	if got := stepNames(op); !equalStrings(got, []string{"check_quota", "provision_resources", "finalize"}) {
		t.Fatalf("steps add_resource = %v", got)
	}
	storedReq := decodeReq(t, op)
	if storedReq.Service != nil || storedReq.ServiceID != "s-billing-api" || storedReq.Type != TypeAddResource {
		t.Fatalf("stored request = %+v", storedReq)
	}

	active := waitTerminal(t, st, op.ID)
	if active.Status != domain.OpActive {
		t.Fatalf("статус = %q, want active (error=%q)", active.Status, active.Error)
	}
	allStepsDone(t, active)

	// Ресурс добавлен в группу сервиса.
	after, err := st.ListResourcesByService("s-billing-api")
	if err != nil || len(after) != 4 {
		t.Fatalf("ресурсов у s-billing-api = %d, %v, want 4", len(after), err)
	}
	var added *domain.Resource
	for i := range after {
		if after[i].Name == "billing-api-extra-cache" {
			added = &after[i]
		}
	}
	if added == nil {
		t.Fatalf("новый ресурс не найден: %+v", after)
	}
	if added.Type != domain.ResourceMemcached || added.GroupID != "g-billing" || added.ServiceID != "s-billing-api" ||
		added.Status != "active" || added.Params["size"] != "128Mi" {
		t.Fatalf("added resource = %+v", added)
	}
	if ids := active.Result["resource_ids"].([]string); len(ids) != 1 || ids[0] != added.ID {
		t.Fatalf("Result resource_ids = %v, want [%s]", active.Result["resource_ids"], added.ID)
	}
	msg, _ := active.Result["message"].(string)
	if msg == "" {
		t.Fatal("add_resource: пустое message в Result")
	}
	// Адрес/ручки берутся у существующей VM сервиса (seed: billing-api → 10.10.0.1).
	if addr, _ := active.Result["address"].(string); addr != "http://10.10.0.1:8080" {
		t.Fatalf("add_resource address = %q, want http://10.10.0.1:8080", addr)
	}
	if eps, ok := active.Result["endpoints"].([]string); !ok || !containsString(eps, "grpc://10.10.0.1:50051") {
		t.Fatalf("add_resource endpoints = %v", active.Result["endpoints"])
	}

	// Ничего лишнего не создано: ни VM, ни деплоя, ни IP.
	if stats := h.st.stats(); stats.createVM != 0 || stats.createDeploy != 0 || stats.allocateIP != 0 || stats.createResource != 1 || stats.createService != 0 {
		t.Fatalf("stats = %+v, want только createResource=1", stats)
	}
	if h.ans.Calls() != 0 {
		t.Fatalf("add_resource не должен вызывать ansible: calls=%d", h.ans.Calls())
	}
	// Сервис остаётся активным, статус не сброшен.
	if svc, _ := st.GetService("s-billing-api"); svc.Status != domain.ServiceActive {
		t.Fatalf("service status = %q, want active", svc.Status)
	}
	if logs := findAudit(t, st, "g-billing", "operation.completed", op.ID); len(logs) != 1 {
		t.Fatalf("audit operation.completed = %+v, want 1", logs)
	}
}

// --- 4. Имена ресурсов по умолчанию и cpu/ram для VM ---

func TestDefaultNamesAndVMSpec(t *testing.T) {
	h := newDemoHarness(t)
	ctx := context.Background()
	st := h.st

	req := Request{
		IdempotencyKey: "defaults-1",
		GroupID:        "g-billing",
		UserID:         "u-lead-billing",
		Type:           TypeCreateService,
		Service: &domain.Service{
			GroupID: "g-billing",
			Name:    "Default Names",
			Slug:    "default-names",
			// EtcdPrefix/DocsURL/GrafanaURL/RepoURL не заданы — движок подставляет разумные значения.
		},
		Resources: []ResourceSpec{
			{Type: domain.ResourcePostgres},
			{Type: domain.ResourceKafka},
			{Type: domain.ResourceRedis},
			{Type: domain.ResourceMemcached},
			{Type: domain.ResourceCPU, Params: map[string]any{"cores": 4}},
			{Type: domain.ResourceRAM, Params: map[string]any{"gb": 8}},
		},
	}
	op, err := h.eng.Create(ctx, req)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := h.eng.Run(ctx, op.ID); err != nil {
		t.Fatalf("Run: %v", err)
	}
	done, _ := st.GetOperation(op.ID)
	if done.Status != domain.OpActive {
		t.Fatalf("status = %q, want active (error=%q)", done.Status, done.Error)
	}
	allStepsDone(t, done)

	// VM: cpu/ram из параметров ресурсов cpu/ram.
	vms, _ := st.ListVMsByService(op.ServiceID)
	if len(vms) != 1 {
		t.Fatalf("VMs = %d, want 1", len(vms))
	}
	if vms[0].CPU != 4 || vms[0].RAM != 8 {
		t.Fatalf("VM cpu/ram = %d/%d, want 4/8 из параметров", vms[0].CPU, vms[0].RAM)
	}

	// Имена ресурсов по умолчанию: <slug>-db/-topic/-cache/-memcached/-cpu/-ram.
	wantNames := map[domain.ResourceType]string{
		domain.ResourcePostgres:  "default-names-db",
		domain.ResourceKafka:     "default-names-topic",
		domain.ResourceRedis:     "default-names-cache",
		domain.ResourceMemcached: "default-names-memcached",
		domain.ResourceCPU:       "default-names-cpu",
		domain.ResourceRAM:       "default-names-ram",
	}
	resources, _ := st.ListResourcesByService(op.ServiceID)
	if len(resources) != len(wantNames) {
		t.Fatalf("resources = %d, want %d: %+v", len(resources), len(wantNames), resources)
	}
	for _, r := range resources {
		if want := wantNames[r.Type]; r.Name != want {
			t.Errorf("resource %s: name = %q, want %q", r.Type, r.Name, want)
		}
		if r.Params == nil && (r.Type == domain.ResourceCPU || r.Type == domain.ResourceRAM) {
			t.Errorf("resource %s: params потеряны", r.Type)
		}
	}

	// Сервис: EtcdPrefix подставлен по slug; пустые docs/grafana не попадают в links.
	svc, _ := st.GetService(op.ServiceID)
	if svc.EtcdPrefix != "/gamma/services/default-names/config/" {
		t.Errorf("EtcdPrefix = %q", svc.EtcdPrefix)
	}
	if svc.Name != "Default Names" || svc.Status != domain.ServiceActive {
		t.Errorf("service = %+v", svc)
	}
	if _, ok := done.Result["links"]; ok {
		t.Errorf("links = %v, want отсутствует при пустых docs/grafana", done.Result["links"])
	}
	if _, ok := done.Result["endpoints"]; !ok {
		t.Error("endpoints отсутствуют в Result")
	}
	if done.Result["address"] != "http://"+vms[0].IP+":8080" {
		t.Errorf("address = %v", done.Result["address"])
	}

	// add_resource с пустым именем получает <slug>-memcached.
	opAdd, err := h.eng.Create(ctx, Request{
		IdempotencyKey: "defaults-add-1",
		GroupID:        "g-billing",
		UserID:         "u-lead-billing",
		Type:           TypeAddResource,
		ServiceID:      "s-billing-api",
		Resources:      []ResourceSpec{{Type: domain.ResourceMemcached}},
	})
	if err != nil {
		t.Fatalf("Create(add_resource): %v", err)
	}
	if err := h.eng.Run(ctx, opAdd.ID); err != nil {
		t.Fatalf("Run(add_resource): %v", err)
	}
	added, _ := st.ListResourcesByService("s-billing-api")
	foundDefault := false
	for _, r := range added {
		if r.Type == domain.ResourceMemcached && r.Name == "billing-api-memcached" {
			foundDefault = true
		}
	}
	if !foundDefault {
		t.Fatalf("add_resource без имени не создал billing-api-memcached: %+v", added)
	}
}

// --- 5. Пустые квоты = без лимита ---

func TestNoQuotaMeansUnlimited(t *testing.T) {
	base := store.NewMemory()
	if err := base.Seed(domain.SeedData{
		Groups:      []domain.Group{{ID: "g1", Name: "team-one", Slug: "team-one"}},
		NetBoxPools: []domain.NetBoxPool{{ID: "pool-1", CIDR: "10.20.0.0/24"}},
	}); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	h := newHarness(t, base)
	ctx := context.Background()

	op, err := h.eng.Create(ctx, Request{
		GroupID: "g1",
		UserID:  "u1",
		Type:    TypeCreateService,
		Service: &domain.Service{GroupID: "g1", Name: "No Quota", Slug: "no-quota"},
		Resources: []ResourceSpec{
			{Type: domain.ResourcePostgres, Name: "nq-db"},
			{Type: domain.ResourceMemcached, Name: "nq-mc"},
		},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := h.eng.Run(ctx, op.ID); err != nil {
		t.Fatalf("Run (без квот лимита нет): %v", err)
	}
	done, _ := base.GetOperation(op.ID)
	if done.Status != domain.OpActive {
		t.Fatalf("status = %q, want active (error=%q)", done.Status, done.Error)
	}
	res, _ := base.ListResourcesByService(op.ServiceID)
	if len(res) != 2 {
		t.Fatalf("resources = %d, want 2", len(res))
	}
	if vms, _ := base.ListVMsByService(op.ServiceID); len(vms) != 1 || !strings.HasPrefix(vms[0].IP, "10.20.0.") {
		t.Fatalf("VMs = %+v, want 1 VM из пула 10.20.0.0/24", vms)
	}
}

// --- 6. nil Ansible = встроенная имитация ---

func TestNilAnsibleSimulation(t *testing.T) {
	h := newDemoHarness(t, func(o *Options) { o.Ansible = nil })
	ctx := context.Background()
	op, err := h.eng.Create(ctx, createRequest("nil-ansible-1"))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := h.eng.Run(ctx, op.ID); err != nil {
		t.Fatalf("Run с Ansible=nil: %v", err)
	}
	done, _ := h.st.GetOperation(op.ID)
	if done.Status != domain.OpActive {
		t.Fatalf("status = %q, want active (error=%q)", done.Status, done.Error)
	}
	allStepsDone(t, done)
	if st := stepOf(t, done, "ansible_bootstrap"); !strings.Contains(strings.ToLower(st.Message), "memory") {
		t.Fatalf("ansible step message = %q, want отметку memory-режима", st.Message)
	}
	if vms, _ := h.st.ListVMsByService(op.ServiceID); len(vms) != 1 {
		t.Fatalf("VMs = %d, want 1", len(vms))
	}
}

// --- 7. Валидация запросов и ошибки Run ---

func TestCreateValidation(t *testing.T) {
	h := newDemoHarness(t)
	ctx := context.Background()

	t.Run("unknown type", func(t *testing.T) {
		_, err := h.eng.Create(ctx, Request{Type: "bogus", GroupID: "g-billing"})
		if err == nil {
			t.Fatal("Create: want error")
		}
	})
	t.Run("create_service without Service", func(t *testing.T) {
		_, err := h.eng.Create(ctx, Request{Type: TypeCreateService, GroupID: "g-billing"})
		if err == nil {
			t.Fatal("Create: want error")
		}
	})
	t.Run("create_service without group", func(t *testing.T) {
		_, err := h.eng.Create(ctx, Request{Type: TypeCreateService, Service: &domain.Service{Name: "X", Slug: "x"}})
		if err == nil {
			t.Fatal("Create: want error")
		}
	})
	t.Run("create_service unknown group", func(t *testing.T) {
		_, err := h.eng.Create(ctx, Request{Type: TypeCreateService, GroupID: "no-such-group", Service: &domain.Service{Name: "X", Slug: "x"}})
		if err == nil {
			t.Fatal("Create: want error для неизвестной группы")
		}
	})
	t.Run("add_resource without ServiceID", func(t *testing.T) {
		_, err := h.eng.Create(ctx, Request{Type: TypeAddResource, GroupID: "g-billing", Resources: []ResourceSpec{{Type: domain.ResourceRedis, Name: "r"}}})
		if err == nil {
			t.Fatal("Create: want error")
		}
	})
	t.Run("add_resource unknown service", func(t *testing.T) {
		_, err := h.eng.Create(ctx, Request{Type: TypeAddResource, ServiceID: "s-missing", Resources: []ResourceSpec{{Type: domain.ResourceRedis, Name: "r"}}})
		if !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("err = %v, want wrapping store.ErrNotFound", err)
		}
	})
	t.Run("add_resource without resources", func(t *testing.T) {
		_, err := h.eng.Create(ctx, Request{Type: TypeAddResource, ServiceID: "s-billing-api"})
		if err == nil {
			t.Fatal("Create: want error")
		}
	})
	t.Run("resource without type", func(t *testing.T) {
		_, err := h.eng.Create(ctx, Request{Type: TypeAddResource, ServiceID: "s-billing-api", Resources: []ResourceSpec{{Name: "r"}}})
		if err == nil {
			t.Fatal("Create: want error")
		}
	})
	t.Run("create_service without resources allowed", func(t *testing.T) {
		op, err := h.eng.Create(ctx, Request{
			IdempotencyKey: "no-resources-1",
			GroupID:        "g-billing",
			UserID:         "u-lead-billing",
			Type:           TypeCreateService,
			Service:        &domain.Service{GroupID: "g-billing", Name: "Bare", Slug: "bare"},
		})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		if err := h.eng.Run(ctx, op.ID); err != nil {
			t.Fatalf("Run: %v", err)
		}
		done, _ := h.st.GetOperation(op.ID)
		if done.Status != domain.OpActive {
			t.Fatalf("status = %q, want active (error=%q)", done.Status, done.Error)
		}
		res, _ := h.st.ListResourcesByService(op.ServiceID)
		if len(res) != 0 {
			t.Fatalf("resources = %d, want 0", len(res))
		}
	})
	t.Run("invalid requests do not create operations", func(t *testing.T) {
		// Количество операций в группе не изменилось от невалидных Create выше.
		ops, _ := h.st.ListOperationsByGroup("g-billing")
		for _, op := range ops {
			if op.Type != TypeAddResource && op.Type != TypeCreateService {
				t.Errorf("создана операция с типом %q", op.Type)
			}
		}
	})
}

func TestRunErrors(t *testing.T) {
	h := newDemoHarness(t)
	ctx := context.Background()

	if err := h.eng.Run(ctx, "op-missing"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("Run(missing) err = %v, want wrapping store.ErrNotFound", err)
	}

	// Операция без Params["request"] (например, seeded) — понятная ошибка, состояние не меняется.
	noParams, err := h.st.CreateOperation(domain.Operation{
		ID: "op-no-params", GroupID: "g-billing", ServiceID: "s-billing-api", Type: TypeAddResource,
		Status: domain.OpPending,
		Steps:  []domain.OperationStep{{Name: "check_quota", Status: domain.StepPending}},
	})
	if err != nil {
		t.Fatalf("CreateOperation: %v", err)
	}
	err = h.eng.Run(ctx, noParams.ID)
	if err == nil {
		t.Fatal("Run(op без Params[request]): want error")
	}
	after, _ := h.st.GetOperation(noParams.ID)
	if after.Status != domain.OpPending {
		t.Fatalf("статус операции без параметров изменился на %q", after.Status)
	}
	if res, _ := h.st.ListResourcesByService("s-billing-api"); len(res) != 3 {
		t.Fatalf("операция без параметров создала ресурсы: %d", len(res))
	}

	// Битый Params["request"] — понятная ошибка, состояние не меняется.
	for _, tc := range []struct {
		name   string
		params map[string]any
	}{
		{"request не строка", map[string]any{"request": 123}},
		{"request битый JSON", map[string]any{"request": "{not-json"}},
		{"create_service без Service", map[string]any{"request": `{"type":"create_service","group_id":"g-billing"}`}},
	} {
		opBad, err := h.st.CreateOperation(domain.Operation{
			GroupID: "g-billing", ServiceID: "s-billing-api", Type: TypeCreateService,
			Status: domain.OpPending,
			Steps:  []domain.OperationStep{{Name: "create_service", Status: domain.StepPending}},
			Params: tc.params,
		})
		if err != nil {
			t.Fatalf("CreateOperation(%s): %v", tc.name, err)
		}
		if err := h.eng.Run(ctx, opBad.ID); err == nil {
			t.Errorf("Run(%s): want error", tc.name)
		}
		after, _ := h.st.GetOperation(opBad.ID)
		if after.Status != domain.OpPending {
			t.Errorf("Run(%s) изменил статус на %q", tc.name, after.Status)
		}
	}

	// deleting/deleted — no-op.
	opDel, err := h.st.CreateOperation(domain.Operation{
		ID: "op-deleting", GroupID: "g-billing", ServiceID: "s-billing-api", Type: TypeAddResource,
		Status: domain.OpDeleting,
		Steps:  []domain.OperationStep{{Name: "finalize", Status: domain.StepPending}},
	})
	if err != nil {
		t.Fatalf("CreateOperation(deleting): %v", err)
	}
	if err := h.eng.Run(ctx, opDel.ID); err != nil {
		t.Fatalf("Run(deleting): %v, want nil (no-op)", err)
	}
	if after, _ := h.st.GetOperation(opDel.ID); after.Status != domain.OpDeleting {
		t.Fatalf("Run(deleting) изменил статус на %q", after.Status)
	}

	// Отменённый ctx у Retry — ошибка контекста.
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := h.eng.Retry(canceled, "op-trading-risk"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Retry(canceled ctx) err = %v, want context.Canceled", err)
	}

	// Seeded error-операция: Run не перезапускает error автоматически.
	seeded, err := h.st.GetOperation("op-trading-risk")
	if err != nil || seeded.Status != domain.OpError {
		t.Fatalf("seed op-trading-risk = %+v, %v", seeded, err)
	}
	if err := h.eng.Run(ctx, "op-trading-risk"); err == nil {
		t.Fatal("Run(error-операции): want error (нужен Retry)")
	}
	seededAfter, _ := h.st.GetOperation("op-trading-risk")
	if seededAfter.Status != domain.OpError || seededAfter.Error != seeded.Error {
		t.Fatalf("Run(error) изменил операцию: %+v", seededAfter)
	}
}

// --- 8. Конкурентный Submit с одним ключом ---

func TestConcurrentSubmit(t *testing.T) {
	h := newDemoHarness(t)
	ctx := context.Background()
	st := h.st

	const workers = 10
	req := createRequest("race-key-1") // один и тот же Request (и указатель Service) на всех
	var wg sync.WaitGroup
	results := make([]domain.Operation, workers)
	errs := make([]error, workers)
	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			results[i], errs[i] = h.eng.Submit(ctx, req)
		}(i)
	}
	close(start)
	wg.Wait()

	for i := 0; i < workers; i++ {
		if errs[i] != nil {
			t.Fatalf("Submit #%d: %v", i, errs[i])
		}
		if results[i].ID == "" || results[i].ID != results[0].ID {
			t.Fatalf("Submit #%d вернул %q, want общий ID %q", i, results[i].ID, results[0].ID)
		}
	}
	opID := results[0].ID
	active := waitTerminal(t, st, opID)
	if active.Status != domain.OpActive {
		t.Fatalf("статус = %q, want active (error=%q)", active.Status, active.Error)
	}
	allStepsDone(t, active)

	// Ровно одна операция с данным ключом и один набор артефактов.
	byKey, err := st.GetOperationByIdempotencyKey("race-key-1")
	if err != nil || byKey.ID != opID {
		t.Fatalf("GetOperationByIdempotencyKey = %+v, %v", byKey, err)
	}
	vms, _ := st.ListVMsByService(active.ServiceID)
	if len(vms) != 1 {
		t.Fatalf("VMs = %d, want 1", len(vms))
	}
	res, _ := st.ListResourcesByService(active.ServiceID)
	if len(res) != 2 {
		t.Fatalf("resources = %d, want 2", len(res))
	}
	deps, _ := st.ListDeploysByService(active.ServiceID)
	if len(deps) != 1 {
		t.Fatalf("deploys = %d, want 1", len(deps))
	}
	if allocs := allocsByService(t, st, active.ServiceID); len(allocs) != 1 {
		t.Fatalf("allocations = %d, want 1", len(allocs))
	}
	if got := h.st.stats(); got.createVM != 1 || got.createResource != 2 || got.createDeploy != 1 || got.allocateIP != 1 {
		t.Fatalf("stats = %+v, want без дублей (createVM=1 createResource=2 createDeploy=1 allocateIP=1)", got)
	}
	if h.ans.Calls() != 1 {
		t.Fatalf("ansible calls = %d, want 1", h.ans.Calls())
	}
}

// TestResumeIdempotentArtifacts — возобновление операции (provisioning), когда
// часть артефактов уже создана: шаги переиспользуют существующие сервис/аллокацию/
// VM/деплой и не плодят дубли.
func TestResumeIdempotentArtifacts(t *testing.T) {
	h := newDemoHarness(t)
	ctx := context.Background()
	st := h.st

	op, err := h.eng.Create(ctx, createRequest("resume-1"))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	req := decodeReq(t, op)

	// Имитируем «падение процесса» после шагов create_service..gitlab_deploy:
	// сервис, аллокация, VM и деплой уже созданы, Result заполнен, статус provisioning.
	svc := *req.Service
	svc.Status = domain.ServicePending
	svc.CreatedAt = h.clock.Now()
	if _, err := st.CreateService(svc); err != nil {
		t.Fatalf("CreateService: %v", err)
	}
	alloc, err := st.AllocateIP("pool-vm-main", op.ServiceID, op.ID)
	if err != nil {
		t.Fatalf("AllocateIP: %v", err)
	}
	vm, err := st.CreateVM(domain.VM{
		ServiceID: op.ServiceID, OperationID: op.ID, Name: "payments-api-vm",
		IP: alloc.IP, CPU: 2, RAM: 4, Provider: "vx-mock", Status: "running", CreatedAt: h.clock.Now(),
	})
	if err != nil {
		t.Fatalf("CreateVM: %v", err)
	}
	dep, err := st.CreateDeploy(domain.Deploy{
		ServiceID: op.ServiceID, RepoURL: req.Service.RepoURL, Branch: "main", CommitSHA: "deadbeef", Status: "success", Log: "ok", CreatedAt: h.clock.Now(),
	})
	if err != nil {
		t.Fatalf("CreateDeploy: %v", err)
	}

	op, _ = st.GetOperation(op.ID)
	op.Status = domain.OpProvisioning
	op.UpdatedAt = h.clock.Now()
	op.Result = map[string]any{"ip": alloc.IP, "alloc_id": alloc.ID, "vm_id": vm.ID, "deploy_id": dep.ID}
	for i := range op.Steps {
		op.Steps[i].Status = domain.StepPending
		if op.Steps[i].Name == "create_service" {
			// create_service тоже оставим pending: шаг должен увидеть существующий сервис.
			op.Steps[i].Status = domain.StepDone
			op.Steps[i].Message = "created before crash"
			op.Steps[i].StartedAt = h.clock.Now()
			op.Steps[i].FinishedAt = h.clock.Now()
		}
	}
	if err := st.UpdateOperation(op); err != nil {
		t.Fatalf("UpdateOperation: %v", err)
	}

	if err := h.eng.Run(ctx, op.ID); err != nil {
		t.Fatalf("Run(resume): %v", err)
	}
	done, _ := st.GetOperation(op.ID)
	if done.Status != domain.OpActive {
		t.Fatalf("status = %q, want active (error=%q)", done.Status, done.Error)
	}
	allStepsDone(t, done)

	// Артефакты переиспользованы: новых VM/деплоев/аллокаций нет.
	if vms, _ := st.ListVMsByService(op.ServiceID); len(vms) != 1 || vms[0].ID != vm.ID {
		t.Fatalf("VMs = %+v, want существующую %s", vms, vm.ID)
	}
	if allocs := allocsByService(t, st, op.ServiceID); len(allocs) != 1 || allocs[0].ID != alloc.ID || allocs[0].IP != alloc.IP {
		t.Fatalf("allocations = %+v, want существующую %s", allocs, alloc.ID)
	}
	if deps, _ := st.ListDeploysByService(op.ServiceID); len(deps) != 1 || deps[0].ID != dep.ID {
		t.Fatalf("deploys = %+v, want существующий %s", deps, dep.ID)
	}
	// Ресурсы созданы один раз (provision_resources ещё не выполнялся).
	if res, _ := st.ListResourcesByService(op.ServiceID); len(res) != 2 {
		t.Fatalf("resources = %d, want 2", len(res))
	}
	stats := h.st.stats()
	if stats.createService != 1 || stats.createVM != 1 || stats.createDeploy != 1 {
		t.Errorf("stats = %+v, want createService=1 createVM=1 createDeploy=1 (без дублей)", stats)
	}
	if stats.createResource != 2 {
		t.Errorf("createResource = %d, want 2", stats.createResource)
	}
	if h.ans.Calls() != 1 {
		t.Errorf("ansible calls = %d, want 1", h.ans.Calls())
	}
	if done.Result["vm_id"] != vm.ID || done.Result["address"] != "http://"+alloc.IP+":8080" {
		t.Fatalf("Result = %v", done.Result)
	}
	if svcAfter, _ := st.GetService(op.ServiceID); svcAfter.Status != domain.ServiceActive {
		t.Fatalf("service status = %q, want active", svcAfter.Status)
	}
}

// TestRunCanceledContext — отменённый контекст (например, RunTimeout) прерывает
// выполнение до начала шага: операция error, компенсация, артефактов нет.
func TestRunCanceledContext(t *testing.T) {
	h := newDemoHarness(t)
	ctx := context.Background()

	op, err := h.eng.Create(ctx, createRequest("cancel-1"))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	runErr := h.eng.Run(canceled, op.ID)
	if runErr == nil || !errors.Is(runErr, context.Canceled) {
		t.Fatalf("Run(canceled) err = %v, want wrapping context.Canceled", runErr)
	}
	done, _ := mustGetOperation(t, h, op.ID)
	if done.Status != domain.OpError {
		t.Fatalf("status = %q, want error", done.Status)
	}
	if step := stepOf(t, done, "create_service"); step.Status != domain.StepError || !strings.Contains(step.Message, "context canceled") {
		t.Fatalf("шаг create_service = %+v, want error с context canceled", step)
	}
	if _, err := h.st.GetService(op.ServiceID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("сервис не должен быть создан при отменённом контексте: err=%v", err)
	}
	assertNoArtifacts(t, h.st, op.ServiceID)
	if logs := findAudit(t, h.st, "g-billing", "operation.compensated", op.ID); len(logs) != 1 {
		t.Fatalf("audit operation.compensated = %+v, want 1", logs)
	}
	if h.ans.Calls() != 0 {
		t.Fatalf("ansible calls = %d, want 0", h.ans.Calls())
	}
}

// mustGetOperation — чтение операции из хранилища harness-а (падает при ошибке).
func mustGetOperation(t *testing.T, h *harness, id string) (domain.Operation, error) {
	t.Helper()
	op, err := h.st.GetOperation(id)
	if err != nil {
		t.Fatalf("GetOperation(%s): %v", id, err)
	}
	return op, err
}

// TestSlugifyAndDerivedSlug — slug из имени (если не задан) и нормализация slug.
func TestSlugifyAndDerivedSlug(t *testing.T) {
	cases := map[string]string{
		"Payments API":        "payments-api",
		"  Billing_Worker 2 ": "billing-worker-2",
		"A--B..C":             "a-b-c",
		"API":                 "api",
		"___":                 "",
		"Привет":              "",
		"orders/v2.service":   "orders-v2-service",
		"  ":                  "",
	}
	for in, want := range cases {
		if got := slugify(in); got != want {
			t.Errorf("slugify(%q) = %q, want %q", in, got, want)
		}
	}

	h := newDemoHarness(t)
	ctx := context.Background()
	op, err := h.eng.Create(ctx, Request{
		GroupID: "g-billing",
		UserID:  "u-lead-billing",
		Type:    TypeCreateService,
		Service: &domain.Service{GroupID: "g-billing", Name: "Payments API"},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	req := decodeReq(t, op)
	if req.Service.Slug != "payments-api" {
		t.Fatalf("derived slug = %q, want payments-api", req.Service.Slug)
	}
	if req.Service.Name != "Payments API" {
		t.Fatalf("Name = %q, want без изменений", req.Service.Name)
	}
	if req.Service.Status != domain.ServicePending {
		t.Fatalf("Status = %q, want pending", req.Service.Status)
	}
	if req.Service.EtcdPrefix != "" {
		t.Fatalf("EtcdPrefix = %q, want пусто до создания (подставит шаг create_service)", req.Service.EtcdPrefix)
	}
	// Сервис без имени и slug: slug "service", имя = slug.
	op2, err := h.eng.Create(ctx, Request{
		GroupID: "g-billing",
		UserID:  "u-lead-billing",
		Type:    TypeCreateService,
		Service: &domain.Service{GroupID: "g-billing"},
	})
	if err != nil {
		t.Fatalf("Create(без имени/slug): %v", err)
	}
	req2 := decodeReq(t, op2)
	if req2.Service.Slug != "service" || req2.Service.Name != "service" {
		t.Fatalf("slug/name по умолчанию = %q/%q, want service/service", req2.Service.Slug, req2.Service.Name)
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

package workflow

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"gamma-iaas/internal/domain"
	"gamma-iaas/internal/store"
)

// newFailingAnsibleHarness — harness с ansible, падающим первые failFirst вызовов.
func newFailingAnsibleHarness(t *testing.T, failFirst int, err error) *harness {
	t.Helper()
	h := newDemoHarness(t)
	h.ans.failFirst = failFirst
	h.ans.err = err
	return h
}

// assertNoArtifacts — у сервиса нет VM, IP-аллокаций и деплоев.
func assertNoArtifacts(t *testing.T, st store.Store, serviceID string) {
	t.Helper()
	if vms, err := st.ListVMsByService(serviceID); err != nil || len(vms) != 0 {
		t.Errorf("VMs сервиса %s = %+v, %v, want пусто", serviceID, vms, err)
	}
	if allocs := allocsByService(t, st, serviceID); len(allocs) != 0 {
		t.Errorf("аллокации сервиса %s = %+v, want пусто", serviceID, allocs)
	}
	if deps, err := st.ListDeploysByService(serviceID); err != nil || len(deps) != 0 {
		t.Errorf("деплои сервиса %s = %+v, %v, want пусто", serviceID, deps, err)
	}
}

// --- 4. Превышение квоты ---

func TestQuotaExceededCreateService(t *testing.T) {
	h := newDemoHarness(t)
	ctx := context.Background()
	st := h.st

	// g-billing: memcached 1/3. Запрашиваем 3 новых → 1+3 = 4 > 3.
	req := Request{
		IdempotencyKey: "quota-over-1",
		GroupID:        "g-billing",
		UserID:         "u-lead-billing",
		Type:           TypeCreateService,
		Service:        &domain.Service{GroupID: "g-billing", Name: "Over Quota", Slug: "over-quota"},
		Resources: []ResourceSpec{
			{Type: domain.ResourceMemcached, Name: "oq-mc-1"},
			{Type: domain.ResourceMemcached, Name: "oq-mc-2"},
			{Type: domain.ResourceMemcached, Name: "oq-mc-3"},
		},
	}
	op, err := h.eng.Create(ctx, req)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	runErr := h.eng.Run(ctx, op.ID)
	if runErr == nil {
		t.Fatal("Run при превышении квоты: want error")
	}
	done, _ := st.GetOperation(op.ID)
	if done.Status != domain.OpError {
		t.Fatalf("status = %q, want error", done.Status)
	}
	if !strings.Contains(done.Error, "check_quota") || !strings.Contains(done.Error, "memcached") || !strings.Contains(done.Error, "квот") {
		t.Fatalf("Error = %q, want упоминание check_quota, memcached и квоты", done.Error)
	}
	if step := stepOf(t, done, "check_quota"); step.Status != domain.StepError || step.Message == "" {
		t.Fatalf("шаг check_quota = %+v, want error с сообщением", step)
	}
	if step := stepOf(t, done, "create_service"); step.Status != domain.StepDone {
		t.Fatalf("шаг create_service = %+v, want done", step)
	}
	// До netbox/create_vm/provision дело не дошло.
	for _, name := range []string{"netbox_allocate_ip", "create_vm", "ansible_bootstrap", "gitlab_deploy", "provision_resources", "finalize"} {
		if step := stepOf(t, done, name); step.Status != domain.StepPending {
			t.Errorf("шаг %s: статус %q, want pending", name, step.Status)
		}
	}
	assertNoArtifacts(t, st, op.ServiceID)
	if res, _ := st.ListResourcesByService(op.ServiceID); len(res) != 0 {
		t.Fatalf("ресурсы созданы при превышении квоты: %+v", res)
	}
	if got := h.st.stats(); got.allocateIP != 0 || got.createVM != 0 || got.createResource != 0 || got.createDeploy != 0 {
		t.Fatalf("stats = %+v, want никаких создающих вызовов кроме сервиса", got)
	}
	if h.ans.Calls() != 0 {
		t.Fatalf("ansible calls = %d, want 0", h.ans.Calls())
	}
	// Сервис остался в статусе error (компенсация create_service).
	svc, err := st.GetService(op.ServiceID)
	if err != nil {
		t.Fatalf("сервис не найден: %v", err)
	}
	if svc.Status != domain.ServiceError {
		t.Fatalf("service status = %q, want error", svc.Status)
	}
	// Компенсация отмечена в аудите и Result очищен.
	if logs := findAudit(t, st, "g-billing", "operation.compensated", op.ID); len(logs) != 1 {
		t.Fatalf("audit operation.compensated = %+v, want 1", logs)
	}
	for _, key := range []string{"vm_id", "ip", "alloc_id", "address", "endpoints", "resource_ids", "message"} {
		if _, ok := done.Result[key]; ok {
			t.Errorf("Result[%q] = %v, want отсутствует после компенсации", key, done.Result[key])
		}
	}
}

func TestQuotaExceededAddResource(t *testing.T) {
	h := newDemoHarness(t)
	ctx := context.Background()
	st := h.st

	before, _ := st.ListResourcesByService("s-billing-api")
	// g-billing: memcached 1/3; просим 3 новых → 4 > 3.
	op, err := h.eng.Create(ctx, Request{
		IdempotencyKey: "quota-over-add-1",
		GroupID:        "g-billing",
		UserID:         "u-lead-billing",
		Type:           TypeAddResource,
		ServiceID:      "s-billing-api",
		Resources: []ResourceSpec{
			{Type: domain.ResourceMemcached, Name: "add-mc-1"},
			{Type: domain.ResourceMemcached, Name: "add-mc-2"},
			{Type: domain.ResourceMemcached, Name: "add-mc-3"},
		},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := h.eng.Run(ctx, op.ID); err == nil {
		t.Fatal("Run: want error")
	}
	done, _ := st.GetOperation(op.ID)
	if done.Status != domain.OpError {
		t.Fatalf("status = %q, want error", done.Status)
	}
	if step := stepOf(t, done, "check_quota"); step.Status != domain.StepError {
		t.Fatalf("шаг check_quota = %+v, want error", step)
	}
	if step := stepOf(t, done, "provision_resources"); step.Status != domain.StepPending {
		t.Fatalf("шаг provision_resources = %+v, want pending", step)
	}
	after, _ := st.ListResourcesByService("s-billing-api")
	if len(after) != len(before) {
		t.Fatalf("ресурсы созданы при превышении квоты: %d → %d", len(before), len(after))
	}
	if sum := h.st.stats(); sum.createResource != 0 || sum.createVM != 0 || sum.allocateIP != 0 || sum.createDeploy != 0 {
		t.Fatalf("stats = %+v, want без создающих вызовов", sum)
	}
	// add_resource не меняет статус сервиса.
	if svc, _ := st.GetService("s-billing-api"); svc.Status != domain.ServiceActive {
		t.Fatalf("service status = %q, want active", svc.Status)
	}
	if logs := findAudit(t, st, "g-billing", "operation.compensated", op.ID); len(logs) != 1 {
		t.Fatalf("audit operation.compensated = %+v, want 1", logs)
	}
	if _, ok := done.Result["resource_ids"]; ok {
		t.Fatalf("Result resource_ids = %v, want отсутствует", done.Result["resource_ids"])
	}
}

// --- 5. Ошибка ansible + компенсация ---

func TestAnsibleFailureCompensation(t *testing.T) {
	sentinel := errors.New("ssh: connect to host localhost port 22: connection timed out")
	h := newFailingAnsibleHarness(t, 1, sentinel)
	ctx := context.Background()
	st := h.st

	op, err := h.eng.Create(ctx, createRequest("fail-ansible-1"))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	runErr := h.eng.Run(ctx, op.ID)
	if runErr == nil {
		t.Fatal("Run: want error от ansible")
	}
	if !errors.Is(runErr, sentinel) {
		t.Fatalf("Run err = %v, want wrapping sentinel", runErr)
	}

	done, _ := st.GetOperation(op.ID)
	if done.Status != domain.OpError {
		t.Fatalf("status = %q, want error", done.Status)
	}
	if !strings.Contains(done.Error, "ansible_bootstrap") || !strings.Contains(done.Error, "connection timed out") {
		t.Fatalf("Error = %q, want шаг ansible_bootstrap и причину", done.Error)
	}
	if done.UpdatedAt.IsZero() {
		t.Fatal("UpdatedAt не заполнен")
	}

	// Статусы шагов: done до ошибки, error на упавшем, откатанные — снова pending.
	wantStatus := map[string]domain.StepStatus{
		"create_service":      domain.StepDone,
		"check_quota":         domain.StepDone,
		"netbox_allocate_ip":  domain.StepPending, // откатано (IP освобождён)
		"create_vm":           domain.StepPending, // откатано (VM удалена)
		"ansible_bootstrap":   domain.StepError,
		"gitlab_deploy":       domain.StepPending,
		"provision_resources": domain.StepPending,
		"finalize":            domain.StepPending,
	}
	for name, want := range wantStatus {
		if got := stepOf(t, done, name).Status; got != want {
			t.Errorf("шаг %s: статус %q, want %q", name, got, want)
		}
	}
	if step := stepOf(t, done, "ansible_bootstrap"); step.Message == "" || !strings.Contains(step.Message, "connection timed out") {
		t.Errorf("сообщение упавшего шага = %q", step.Message)
	}

	// Компенсация: VM удалена, IP освобождён, ресурсов/деплоев нет, сервис error.
	assertNoArtifacts(t, st, op.ServiceID)
	if res, _ := st.ListResourcesByService(op.ServiceID); len(res) != 0 {
		t.Fatalf("ресурсы не удалены компенсацией: %+v", res)
	}
	svc, err := st.GetService(op.ServiceID)
	if err != nil {
		t.Fatalf("сервис должен остаться (status error): %v", err)
	}
	if svc.Status != domain.ServiceError {
		t.Fatalf("service status = %q, want error", svc.Status)
	}

	// ровно один вызов каждого создающего шага (VM создана и удалена).
	stats := h.st.stats()
	if stats.createService != 1 || stats.allocateIP != 1 || stats.createVM != 1 || stats.createResource != 0 || stats.createDeploy != 0 {
		t.Fatalf("stats = %+v, want createService=1 allocateIP=1 createVM=1 createResource=0 createDeploy=0", stats)
	}
	if h.ans.Calls() != 1 {
		t.Fatalf("ansible calls = %d, want 1", h.ans.Calls())
	}

	// Result очищен от откатанных артефактов.
	for _, key := range []string{"vm_id", "ip", "alloc_id", "address", "endpoints", "resource_ids", "message"} {
		if _, ok := done.Result[key]; ok {
			t.Errorf("Result[%q] = %v, want отсутствует после компенсации", key, done.Result[key])
		}
	}

	// Аудит компенсации.
	logs := findAudit(t, st, "g-billing", "operation.compensated", op.ID)
	if len(logs) != 1 {
		t.Fatalf("audit operation.compensated = %+v, want 1", logs)
	}
	if logs[0].UserID != "u-lead-billing" || logs[0].Detail == "" {
		t.Fatalf("audit entry = %+v", logs[0])
	}
	if completed := findAudit(t, st, "g-billing", "operation.completed", op.ID); len(completed) != 0 {
		t.Fatalf("operation.completed не должен писаться при ошибке: %+v", completed)
	}

	// Повторный Run без Retry — ошибка, состояние не меняется, дублей нет.
	before := h.st.stats()
	if err := h.eng.Run(ctx, op.ID); err == nil {
		t.Fatal("повторный Run(error-операции): want error")
	}
	if after := h.st.stats(); after != before {
		t.Fatalf("повторный Run(error) создал артефакты: %+v → %+v", before, after)
	}
	if h.ans.Calls() != 1 {
		t.Fatalf("повторный Run(error) вызвал ansible: calls=%d", h.ans.Calls())
	}
	again, _ := st.GetOperation(op.ID)
	if again.Status != domain.OpError || again.Error != done.Error {
		t.Fatalf("повторный Run(error) изменил операцию: %+v", again)
	}
}

// --- 6. Retry после ошибки ---

func TestRetryAfterAnsibleFailure(t *testing.T) {
	sentinel := errors.New("ansible: timeout 30s")
	h := newFailingAnsibleHarness(t, 1, sentinel)
	ctx := context.Background()
	st := h.st

	op, err := h.eng.Create(ctx, createRequest("retry-1"))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := h.eng.Run(ctx, op.ID); err == nil {
		t.Fatal("первый Run: want error")
	}

	retried, err := h.eng.Retry(ctx, op.ID)
	if err != nil {
		t.Fatalf("Retry: %v (op=%+v)", err, retried)
	}
	if retried.Status != domain.OpActive {
		t.Fatalf("после Retry статус = %q, want active (error=%q)", retried.Status, retried.Error)
	}
	if retried.Error != "" {
		t.Fatalf("после Retry Error = %q, want пусто", retried.Error)
	}
	allStepsDone(t, retried)

	// Перезапущены только откатанные/невыполненные шаги: create_service и check_quota — нет.
	stats := h.st.stats()
	if stats.createService != 1 {
		t.Errorf("CreateService calls = %d, want 1 (шаг create_service не переделывается)", stats.createService)
	}
	if stats.allocateIP != 2 || stats.createVM != 2 || stats.createDeploy != 1 || stats.createResource != 2 {
		t.Errorf("stats = %+v, want allocateIP=2 createVM=2 createDeploy=1 createResource=2", stats)
	}
	if h.ans.Calls() != 2 {
		t.Errorf("ansible calls = %d, want 2 (падение + успех)", h.ans.Calls())
	}

	// Итог: без дублей, все артефакты на месте, IP совпадает с VM.
	vms, _ := st.ListVMsByService(op.ServiceID)
	if len(vms) != 1 {
		t.Fatalf("VMs = %d, want 1", len(vms))
	}
	vm := vms[0]
	allocs := allocsByService(t, st, op.ServiceID)
	if len(allocs) != 1 || allocs[0].IP != vm.IP {
		t.Fatalf("allocations = %+v, want 1 на IP VM %s", allocs, vm.IP)
	}
	res, _ := st.ListResourcesByService(op.ServiceID)
	if len(res) != 2 {
		t.Fatalf("resources = %d, want 2: %+v", len(res), res)
	}
	deps, _ := st.ListDeploysByService(op.ServiceID)
	if len(deps) != 1 {
		t.Fatalf("deploys = %d, want 1", len(deps))
	}
	svc, _ := st.GetService(op.ServiceID)
	if svc.Status != domain.ServiceActive {
		t.Fatalf("service status = %q, want active", svc.Status)
	}
	if retried.Result["address"] != "http://"+vm.IP+":8080" || retried.Result["ip"] != vm.IP || retried.Result["vm_id"] != vm.ID {
		t.Fatalf("Result после Retry = %v", retried.Result)
	}
	if eps, ok := retried.Result["endpoints"].([]string); !ok || !containsString(eps, "http://"+vm.IP+":8080") || !containsString(eps, "grpc://"+vm.IP+":50051") {
		t.Fatalf("endpoints после Retry = %v", retried.Result["endpoints"])
	}
	if msg, _ := retried.Result["message"].(string); !strings.Contains(msg, "Виртуалка поднялась") || !strings.Contains(msg, vm.IP) {
		t.Fatalf("message после Retry = %q", msg)
	}
	// Аудит: компенсация и завершение.
	if logs := findAudit(t, st, "g-billing", "operation.compensated", op.ID); len(logs) != 1 {
		t.Errorf("audit operation.compensated = %+v, want 1", logs)
	}
	if logs := findAudit(t, st, "g-billing", "operation.completed", op.ID); len(logs) != 1 {
		t.Errorf("audit operation.completed = %+v, want 1", logs)
	}

	// Retry активной операции — вернуть как есть, ничего не делать.
	before := h.st.stats()
	same, err := h.eng.Retry(ctx, op.ID)
	if err != nil {
		t.Fatalf("Retry(active): %v", err)
	}
	if same.Status != domain.OpActive || same.ID != op.ID {
		t.Fatalf("Retry(active) = %+v, want ту же active-операцию", same)
	}
	if after := h.st.stats(); after != before {
		t.Fatalf("Retry(active) создал артефакты: %+v → %+v", before, after)
	}
	if h.ans.Calls() != 2 {
		t.Fatalf("Retry(active) вызвал ansible: calls=%d", h.ans.Calls())
	}

	// Retry pending-операции (создана, но не запускалась) — вернуть как есть, не запускать.
	opPending, err := h.eng.Create(ctx, createRequest("pending-retry-1"))
	if err != nil {
		t.Fatalf("Create(pending): %v", err)
	}
	retriedPending, err := h.eng.Retry(ctx, opPending.ID)
	if err != nil {
		t.Fatalf("Retry(pending): %v", err)
	}
	if retriedPending.Status != domain.OpPending {
		t.Fatalf("Retry(pending) статус = %q, want pending (без запуска)", retriedPending.Status)
	}
	if after := h.st.stats(); after != before {
		t.Fatalf("Retry(pending) запустил операцию: %+v → %+v", before, after)
	}

	// Error-операция без Params["request"]: понятная ошибка, состояние не меняется.
	// (seed-операция op-trading-risk теперь содержит Params["request"] для демо-retry,
	// поэтому сценарий «без параметров» проверяем на отдельной операции.)
	noParams := domain.Operation{
		ID:        "op-no-params",
		GroupID:   "g-trading",
		ServiceID: "s-trading-risk",
		Type:      "create_service",
		Status:    domain.OpError,
		Error:     "seed error",
		Steps:     []domain.OperationStep{{Name: "ansible_bootstrap", Status: domain.StepError}},
		CreatedAt: time.Now(),
	}
	if _, err := st.CreateOperation(noParams); err != nil {
		t.Fatalf("CreateOperation(op-no-params): %v", err)
	}
	seededBefore, err := st.GetOperation("op-no-params")
	if err != nil {
		t.Fatalf("GetOperation(op-no-params): %v", err)
	}
	vmsBefore, _ := st.ListVMsByService("s-trading-risk")
	allocsBefore := allocsByService(t, st, "s-trading-risk")
	_, retryErr := h.eng.Retry(ctx, "op-no-params")
	if retryErr == nil {
		t.Fatal("Retry(без Params): want error")
	}
	if !strings.Contains(strings.ToLower(retryErr.Error()), "params") && !strings.Contains(strings.ToLower(retryErr.Error()), "request") && !strings.Contains(strings.ToLower(retryErr.Error()), "параметр") {
		t.Fatalf("Retry(без Params) err = %v, want понятную ошибку про отсутствие параметров запроса", retryErr)
	}
	seededAfter, _ := st.GetOperation("op-no-params")
	if seededAfter.Status != domain.OpError || seededAfter.Error != seededBefore.Error {
		t.Fatalf("Retry(без Params) изменил операцию: %+v", seededAfter)
	}
	if vmsAfter, _ := st.ListVMsByService("s-trading-risk"); len(vmsAfter) != len(vmsBefore) {
		t.Fatalf("Retry(без Params) создал VM: %d → %d", len(vmsBefore), len(vmsAfter))
	}
	if allocsAfter := allocsByService(t, st, "s-trading-risk"); len(allocsAfter) != len(allocsBefore) {
		t.Fatalf("Retry(без Params) изменил аллокации: %d → %d", len(allocsBefore), len(allocsAfter))
	}
	if h.ans.Calls() != 2 {
		t.Fatalf("Retry(без Params) вызвал ansible: calls=%d", h.ans.Calls())
	}

	// Retry несуществующей операции.
	if _, err := h.eng.Retry(ctx, "op-missing"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("Retry(missing) err = %v, want wrapping store.ErrNotFound", err)
	}
}

// TestLateFailureRetryKeepsDoneSteps — сбой на gitlab_deploy: VM/IP уже созданы,
// компенсация откатывает их, а шаги create_service/check_quota не переделываются.
func TestLateFailureRetryKeepsDoneSteps(t *testing.T) {
	sentinel := errors.New("gitlab: 503 service unavailable")
	h := newDemoHarness(t)
	h.st.failDeploy = 1
	h.st.deployErr = sentinel
	ctx := context.Background()
	st := h.st

	op, err := h.eng.Create(ctx, createRequest("late-fail-1"))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	runErr := h.eng.Run(ctx, op.ID)
	if runErr == nil || !errors.Is(runErr, sentinel) {
		t.Fatalf("Run err = %v, want wrapping sentinel", runErr)
	}

	failed, _ := st.GetOperation(op.ID)
	if failed.Status != domain.OpError {
		t.Fatalf("status = %q, want error", failed.Status)
	}
	if !strings.Contains(failed.Error, "gitlab_deploy") || !strings.Contains(failed.Error, "503") {
		t.Fatalf("Error = %q, want упоминание gitlab_deploy", failed.Error)
	}
	wantStatus := map[string]domain.StepStatus{
		"create_service":      domain.StepDone,
		"check_quota":         domain.StepDone,
		"netbox_allocate_ip":  domain.StepPending,
		"create_vm":           domain.StepPending,
		"ansible_bootstrap":   domain.StepPending,
		"gitlab_deploy":       domain.StepError,
		"provision_resources": domain.StepPending,
		"finalize":            domain.StepPending,
	}
	for name, want := range wantStatus {
		if got := stepOf(t, failed, name).Status; got != want {
			t.Errorf("шаг %s: статус %q, want %q", name, got, want)
		}
	}
	assertNoArtifacts(t, st, op.ServiceID)
	if res, _ := st.ListResourcesByService(op.ServiceID); len(res) != 0 {
		t.Fatalf("ресурсы не удалены: %+v", res)
	}
	if svc, _ := st.GetService(op.ServiceID); svc.Status != domain.ServiceError {
		t.Fatalf("service status = %q, want error", svc.Status)
	}
	// VM и IP создавались (и были откатаны).
	stats := h.st.stats()
	if stats.createVM != 1 || stats.allocateIP != 1 || stats.createDeploy != 1 || stats.createService != 1 {
		t.Fatalf("stats после сбоя = %+v", stats)
	}

	// Retry: done-шаги create_service и check_quota не переделываются.
	retried, err := h.eng.Retry(ctx, op.ID)
	if err != nil {
		t.Fatalf("Retry: %v", err)
	}
	if retried.Status != domain.OpActive {
		t.Fatalf("после Retry статус = %q, want active (error=%q)", retried.Status, retried.Error)
	}
	allStepsDone(t, retried)

	stats = h.st.stats()
	if stats.createService != 1 {
		t.Errorf("CreateService calls = %d, want 1 (done-шаг не переделывается)", stats.createService)
	}
	if stats.allocateIP != 2 || stats.createVM != 2 || stats.createDeploy != 2 || stats.createResource != 2 {
		t.Errorf("stats после Retry = %+v, want allocateIP=2 createVM=2 createDeploy=2 createResource=2", stats)
	}
	if h.ans.Calls() != 2 {
		t.Errorf("ansible calls = %d, want 2 (ansible перезапускается вместе с новой VM)", h.ans.Calls())
	}

	vms, _ := st.ListVMsByService(op.ServiceID)
	if len(vms) != 1 {
		t.Fatalf("VMs = %d, want 1", len(vms))
	}
	if deps, _ := st.ListDeploysByService(op.ServiceID); len(deps) != 1 {
		t.Fatalf("deploys = %d, want 1", len(deps))
	}
	if res, _ := st.ListResourcesByService(op.ServiceID); len(res) != 2 {
		t.Fatalf("resources = %d, want 2", len(res))
	}
	if allocs := allocsByService(t, st, op.ServiceID); len(allocs) != 1 || allocs[0].IP != vms[0].IP {
		t.Fatalf("allocations = %+v, want 1 на IP VM %s", allocs, vms[0].IP)
	}
	if svc, _ := st.GetService(op.ServiceID); svc.Status != domain.ServiceActive {
		t.Fatalf("service status = %q, want active", svc.Status)
	}
	if retried.Result["address"] != "http://"+vms[0].IP+":8080" {
		t.Fatalf("Result address = %v", retried.Result["address"])
	}
}

// TestResourceProvisionFailureCompensation — сбой на provision_resources:
// созданные этой операцией ресурсы откатываются, ранее существовавшие — нет.
func TestResourceProvisionFailureCompensation(t *testing.T) {
	sentinel := errors.New("postgres: no capacity")
	h := newDemoHarness(t)
	h.st.failResourceAt = 2 // первый ресурс создаётся, второй падает
	h.st.resourceErr = sentinel
	ctx := context.Background()
	st := h.st

	// У s-billing-api уже есть 3 ресурса из seed (pg, kafka, redis) — их трогать нельзя.
	before, _ := st.ListResourcesByService("s-billing-api")
	if len(before) != 3 {
		t.Fatalf("seed resources s-billing-api = %d, want 3", len(before))
	}

	op, err := h.eng.Create(ctx, Request{
		IdempotencyKey: "res-fail-1",
		GroupID:        "g-billing",
		UserID:         "u-lead-billing",
		Type:           TypeAddResource,
		ServiceID:      "s-billing-api",
		Resources: []ResourceSpec{
			{Type: domain.ResourceMemcached, Name: "new-mc-1"},
			{Type: domain.ResourceMemcached, Name: "new-mc-2"},
		},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	runErr := h.eng.Run(ctx, op.ID)
	if runErr == nil || !errors.Is(runErr, sentinel) {
		t.Fatalf("Run err = %v, want wrapping sentinel", runErr)
	}

	failed, _ := st.GetOperation(op.ID)
	if failed.Status != domain.OpError {
		t.Fatalf("status = %q, want error", failed.Status)
	}
	if step := stepOf(t, failed, "provision_resources"); step.Status != domain.StepError || !strings.Contains(step.Message, "no capacity") {
		t.Fatalf("шаг provision_resources = %+v, want error с причиной", step)
	}
	// Первый созданный ресурс откатан, seed-ресурсы не тронуты.
	afterFail, _ := st.ListResourcesByService("s-billing-api")
	if len(afterFail) != 3 {
		t.Fatalf("ресурсы после компенсации = %d, want 3 (seed не тронуты, new-mc-1 удалён): %+v", len(afterFail), afterFail)
	}
	for _, r := range afterFail {
		if r.Name == "new-mc-1" || r.Name == "new-mc-2" {
			t.Fatalf("ресурс операции не удалён компенсацией: %+v", r)
		}
	}
	if svc, _ := st.GetService("s-billing-api"); svc.Status != domain.ServiceActive {
		t.Fatalf("add_resource compensation не должен менять статус сервиса: %q", svc.Status)
	}
	// IP-аллокация существующей VM сервиса (seed: 10.10.0.1) не должна освобождаться:
	// add_resource не создавал IP/VM.
	if allocs := allocsByService(t, st, "s-billing-api"); len(allocs) != 1 || allocs[0].IP != "10.10.0.1" {
		t.Fatalf("add_resource compensation тронул аллокации сервиса: %+v", allocs)
	}
	if logs := findAudit(t, st, "g-billing", "operation.compensated", op.ID); len(logs) != 1 {
		t.Fatalf("audit operation.compensated = %+v, want 1", logs)
	}
	if _, ok := failed.Result["resource_ids"]; ok {
		t.Fatalf("Result resource_ids = %v, want отсутствует после отката", failed.Result["resource_ids"])
	}
	// check_quota выполнен (done), упавший provision_resources — error, finalize — pending.
	if got := stepOf(t, failed, "check_quota").Status; got != domain.StepDone {
		t.Fatalf("шаг check_quota после сбоя = %q, want done", got)
	}
	if got := stepOf(t, failed, "provision_resources").Status; got != domain.StepError {
		t.Fatalf("шаг provision_resources после сбоя = %q, want error", got)
	}
	if got := stepOf(t, failed, "finalize").Status; got != domain.StepPending {
		t.Fatalf("шаг finalize после сбоя = %q, want pending", got)
	}

	// Retry: check_quota не переделывается, ресурсы создаются заново, seed цел.
	retried, err := h.eng.Retry(ctx, op.ID)
	if err != nil {
		t.Fatalf("Retry: %v", err)
	}
	if retried.Status != domain.OpActive {
		t.Fatalf("после Retry статус = %q, want active (error=%q)", retried.Status, retried.Error)
	}
	allStepsDone(t, retried)
	final, _ := st.ListResourcesByService("s-billing-api")
	if len(final) != 5 {
		t.Fatalf("ресурсы после Retry = %d, want 5 (3 seed + 2 новых): %+v", len(final), final)
	}
	seedIntact := 0
	for _, r := range final {
		switch r.Name {
		case "billing-api-db", "billing-api-cache", "billing-api-redis":
			seedIntact++
		}
	}
	// В seed у billing-api: r-billing-api-pg (billing-api-db), r-billing-api-kafka (billing-events), r-billing-api-redis (billing-api-cache).
	if seedIntact != 2 {
		t.Errorf("seed-ресурсы не все на месте: %d из 2 (billing-api-db, billing-api-cache): %+v", seedIntact, final)
	}
	if ids := retried.Result["resource_ids"].([]string); len(ids) != 2 {
		t.Fatalf("Result resource_ids после Retry = %v, want 2 ID", retried.Result["resource_ids"])
	}
	// check_quota не переделывался: 2 вызова в первой попытке (1 успешный + 1 упавший) + 2 при Retry.
	if got := h.st.stats(); got.createResource != 4 {
		t.Errorf("CreateResource calls = %d, want 4 (1 упавший + 3 успешных)", got.createResource)
	}
	// IT-аллокация seed (10.10.0.1) так и осталась единственной у сервиса.
	if allocs := allocsByService(t, st, "s-billing-api"); len(allocs) != 1 || allocs[0].IP != "10.10.0.1" {
		t.Errorf("аллокации сервиса после Retry = %+v, want только seed 10.10.0.1", allocs)
	}
}

// --- 7. Reconcile ---

func TestReconcile(t *testing.T) {
	h := newDemoHarness(t) // StuckAfter = time.Hour
	ctx := context.Background()
	st := h.st
	t0 := h.clock.Now()

	// opA: «зависла» в provisioning на шаге netbox_allocate_ip.
	opA, err := h.eng.Create(ctx, createRequest("stuck-1"))
	if err != nil {
		t.Fatalf("Create(opA): %v", err)
	}
	reqA := decodeReq(t, opA)
	svcA := *reqA.Service
	svcA.Status = domain.ServicePending
	if _, err := st.CreateService(svcA); err != nil {
		t.Fatalf("CreateService(opA): %v", err)
	}
	opA, _ = st.GetOperation(opA.ID)
	opA.Status = domain.OpProvisioning
	opA.UpdatedAt = t0
	for i := range opA.Steps {
		switch opA.Steps[i].Name {
		case "create_service", "check_quota":
			opA.Steps[i].Status = domain.StepDone
			opA.Steps[i].Message = "выполнено до зависания (тест)"
			opA.Steps[i].StartedAt = t0
			opA.Steps[i].FinishedAt = t0
		case "netbox_allocate_ip":
			opA.Steps[i].Status = domain.StepRunning
			opA.Steps[i].StartedAt = t0
		}
	}
	if err := st.UpdateOperation(opA); err != nil {
		t.Fatalf("UpdateOperation(opA): %v", err)
	}

	// Время идёт: opA становится старше StuckAfter.
	h.clock.Advance(2 * time.Hour)
	now := h.clock.Now()

	// opB: свежая provisioning-операция (моложе StuckAfter).
	opB, err := h.eng.Create(ctx, createRequest("fresh-1"))
	if err != nil {
		t.Fatalf("Create(opB): %v", err)
	}
	opB, _ = st.GetOperation(opB.ID)
	opB.Status = domain.OpProvisioning
	opB.UpdatedAt = now
	if err := st.UpdateOperation(opB); err != nil {
		t.Fatalf("UpdateOperation(opB): %v", err)
	}

	// opC: старая активная операция — Reconcile не должен её трогать.
	opC, err := h.eng.Create(ctx, createRequest("active-old-1"))
	if err != nil {
		t.Fatalf("Create(opC): %v", err)
	}
	opC, _ = st.GetOperation(opC.ID)
	opC.Status = domain.OpActive
	opC.UpdatedAt = t0
	if err := st.UpdateOperation(opC); err != nil {
		t.Fatalf("UpdateOperation(opC): %v", err)
	}

	results, err := h.eng.Reconcile(ctx)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("Reconcile results = %+v, want 1 (только opA)", results)
	}
	if results[0].OperationID != opA.ID || results[0].Action != "marked_error" {
		t.Fatalf("Reconcile result = %+v, want opA + marked_error", results[0])
	}
	if ActionMarkedError != "marked_error" {
		t.Fatalf("ActionMarkedError = %q, want marked_error", ActionMarkedError)
	}
	if results[0].Message == "" {
		t.Fatal("Reconcile result message пуст")
	}

	// opA помечена error, зависший шаг — error, done-шаги сохранены.
	gotA, _ := st.GetOperation(opA.ID)
	if gotA.Status != domain.OpError {
		t.Fatalf("opA status = %q, want error", gotA.Status)
	}
	if gotA.Error == "" || !strings.Contains(gotA.Error, "provisioning") {
		t.Fatalf("opA Error = %q, want упоминание зависания в provisioning", gotA.Error)
	}
	if !gotA.UpdatedAt.Equal(now) {
		t.Errorf("opA UpdatedAt = %v, want %v", gotA.UpdatedAt, now)
	}
	if step := stepOf(t, gotA, "netbox_allocate_ip"); step.Status != domain.StepError || step.Message == "" || step.FinishedAt.IsZero() {
		t.Errorf("зависший шаг = %+v, want error с сообщением и FinishedAt", step)
	}
	for _, name := range []string{"create_service", "check_quota"} {
		if step := stepOf(t, gotA, name); step.Status != domain.StepDone {
			t.Errorf("done-шаг %s изменён на %q", name, step.Status)
		}
	}
	for _, name := range []string{"create_vm", "ansible_bootstrap", "gitlab_deploy", "provision_resources", "finalize"} {
		if step := stepOf(t, gotA, name); step.Status != domain.StepPending {
			t.Errorf("шаг %s: статус %q, want pending", name, step.Status)
		}
	}

	// opB и opC не затронуты.
	if gotB, _ := st.GetOperation(opB.ID); gotB.Status != domain.OpProvisioning || gotB.Error != "" {
		t.Fatalf("свежая opB изменена: %+v", gotB)
	}
	if gotC, _ := st.GetOperation(opC.ID); gotC.Status != domain.OpActive {
		t.Fatalf("активная opC изменена: %+v", gotC)
	}

	// Аудит marked_error.
	logs := findAudit(t, st, "g-billing", "operation.marked_error", opA.ID)
	if len(logs) != 1 {
		t.Fatalf("audit operation.marked_error = %+v, want 1", logs)
	}
	if logs[0].Detail == "" || !logs[0].TS.Equal(now) {
		t.Fatalf("audit entry = %+v", logs[0])
	}

	// Повторный Reconcile идемпотентен: opA уже error, новых результатов нет.
	again, err := h.eng.Reconcile(ctx)
	if err != nil {
		t.Fatalf("Reconcile #2: %v", err)
	}
	if len(again) != 0 {
		t.Fatalf("повторный Reconcile results = %+v, want пусто", again)
	}
	if dup := findAudit(t, st, "g-billing", "operation.marked_error", opA.ID); len(dup) != 1 {
		t.Fatalf("повторный Reconcile продублировал аудит: %+v", dup)
	}

	// Важное свойство: Reconcile НЕ выполняет компенсацию — артефакты done-шагов
	// (сервис) остаются, поэтому Retry может продолжить операцию без дублей.
	if svc, err := st.GetService(opA.ServiceID); err != nil || svc.Status != domain.ServicePending {
		t.Fatalf("Reconcile не должен трогать сервис: %+v, %v", svc, err)
	}
	retried, err := h.eng.Retry(ctx, opA.ID)
	if err != nil {
		t.Fatalf("Retry после Reconcile: %v", err)
	}
	if retried.Status != domain.OpActive {
		t.Fatalf("Retry после Reconcile: статус = %q, want active (error=%q)", retried.Status, retried.Error)
	}
	allStepsDone(t, retried)
	if got := h.st.stats(); got.createService != 1 || got.createVM != 1 || got.createResource != 2 || got.createDeploy != 1 || got.allocateIP != 1 {
		t.Errorf("stats после Retry: %+v, want по одному созданию каждого артефакта", got)
	}
	if h.ans.Calls() != 1 {
		t.Errorf("ansible calls = %d, want 1", h.ans.Calls())
	}
	if svc, _ := st.GetService(opA.ServiceID); svc.Status != domain.ServiceActive {
		t.Errorf("service status = %q, want active", svc.Status)
	}
}

func TestReconcileEmptyStoreAndCtx(t *testing.T) {
	base := store.NewMemory()
	h := newHarness(t, base)
	ctx := context.Background()

	results, err := h.eng.Reconcile(ctx)
	if err != nil {
		t.Fatalf("Reconcile(empty): %v", err)
	}
	if results == nil || len(results) != 0 {
		t.Fatalf("Reconcile(empty) = %#v, want пустой не-nil слайс", results)
	}

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := h.eng.Reconcile(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("Reconcile(canceled ctx) err = %v, want context.Canceled", err)
	}
}

// --- 8. Submit в горутине: асинхронная ошибка ---

func TestSubmitAsyncError(t *testing.T) {
	sentinel := errors.New("ansible: host unreachable")
	h := newFailingAnsibleHarness(t, 1, sentinel)
	ctx := context.Background()
	st := h.st

	op, err := h.eng.Submit(ctx, createRequest("async-fail-1"))
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	done := waitTerminal(t, st, op.ID)
	if done.Status != domain.OpError {
		t.Fatalf("статус = %q, want error (после фонового Run)", done.Status)
	}
	if !strings.Contains(done.Error, "ansible_bootstrap") {
		t.Fatalf("Error = %q, want упоминание ansible_bootstrap", done.Error)
	}
	// Компенсация выполнена фоновым Run.
	assertNoArtifacts(t, st, op.ServiceID)
	if res, _ := st.ListResourcesByService(op.ServiceID); len(res) != 0 {
		t.Fatalf("ресурсы не удалены: %+v", res)
	}
	if svc, _ := st.GetService(op.ServiceID); svc.Status != domain.ServiceError {
		t.Fatalf("service status = %q, want error", svc.Status)
	}
	if logs := findAudit(t, st, "g-billing", "operation.compensated", op.ID); len(logs) != 1 {
		t.Fatalf("audit operation.compensated = %+v, want 1", logs)
	}
	if h.ans.Calls() != 1 {
		t.Fatalf("ansible calls = %d, want 1", h.ans.Calls())
	}
}

// TestNewDefaultsAndRunnerContract — New заполняет дефолты, *Engine реализует Runner.
func TestNewDefaultsAndRunnerContract(t *testing.T) {
	var _ Runner = (*Engine)(nil)

	eng := New(Options{Store: store.NewMemory()})
	if eng == nil {
		t.Fatal("New returned nil")
	}
	if eng.now == nil {
		t.Error("New не заполнил Now по умолчанию")
	}
	if eng.stuckAfter <= 0 {
		t.Errorf("New не заполнил StuckAfter по умолчанию: %v", eng.stuckAfter)
	}
	if eng.runTimeout <= 0 {
		t.Errorf("New не заполнил RunTimeout по умолчанию: %v", eng.runTimeout)
	}
}

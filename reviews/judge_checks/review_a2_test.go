// Package judgechecks: дополнительные проверки judge-агента.
// review_a2_test.go — повторная приёмка исправлений store (task-6):
// глубокое копирование, семантика UpdateOperation, резервирование IP в CreateVM,
// UpdateVM/DeleteVM, атомарность Seed.
package judgechecks

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"gamma-iaas/internal/domain"
	"gamma-iaas/internal/store"
)

// TestStoreDeepCopyClosure — P1: вложенные map/slice в Result/Params не
// разделяются с хранилищем ни на входе, ни на выходе (Get/List/ByKey).
func TestStoreDeepCopyClosure(t *testing.T) {
	s := store.NewMemory()
	if err := store.SeedDemo(s); err != nil {
		t.Fatalf("SeedDemo: %v", err)
	}

	// (1) Seeded Result: endpoints/links/address/message — через GetOperation.
	op, err := s.GetOperation("op-billing-api")
	if err != nil {
		t.Fatalf("GetOperation: %v", err)
	}
	op.Result["endpoints"].([]string)[0] = "HACKED"
	op.Result["links"].([]string)[0] = "HACKED"
	op.Result["address"] = "HACKED"
	op.Result["message"] = "HACKED"
	check := func(t *testing.T, got domain.Operation, from string) {
		t.Helper()
		if got.Result["endpoints"].([]string)[0] != "http://10.10.0.1:8080" ||
			got.Result["links"].([]string)[0] != "/api/services/s-billing-api" ||
			got.Result["address"] != "10.10.0.1" || got.Result["message"] == "HACKED" {
			t.Fatalf("%s: внутреннее состояние Result испорчено: %#v", from, got.Result)
		}
	}
	again, _ := s.GetOperation("op-billing-api")
	check(t, again, "GetOperation")

	// (2) GetOperationByIdempotencyKey и List* тоже отдают копии.
	byKey, err := s.GetOperationByIdempotencyKey("seed:create:billing-api")
	if err != nil {
		t.Fatalf("GetOperationByIdempotencyKey: %v", err)
	}
	byKey.Result["endpoints"].([]string)[0] = "HACKED-KEY"
	byKey.Result["links"].([]string)[0] = "HACKED-KEY"
	if got, _ := s.GetOperation("op-billing-api"); got.Result["endpoints"].([]string)[0] != "http://10.10.0.1:8080" {
		t.Fatalf("GetOperationByIdempotencyKey вернул разделяемый Result: %#v", got.Result)
	}
	for _, list := range [][]domain.Operation{mustList(s.ListOperationsByService("s-billing-api")), mustList(s.ListOperationsByGroup("g-billing")), mustList(s.ListOperationsByStatus(domain.OpActive))} {
		for _, o := range list {
			if o.ID != "op-billing-api" {
				continue
			}
			o.Result["endpoints"].([]string)[0] = "HACKED-LIST"
			o.Result["links"].([]string)[0] = "HACKED-LIST"
		}
	}
	check(t, mustOp(s.GetOperation("op-billing-api")), "List*")

	// (3) Входные map/slice в CreateOperation не разделяются с хранилищем.
	inParams := map[string]any{
		"tags":      []string{"a"},
		"resources": []any{map[string]any{"name": "db1"}},
		"nested":    map[string]any{"k": []any{"v"}},
	}
	inResult := map[string]any{"endpoints": []string{"e1"}, "links": []string{"l1"}}
	if _, err := s.CreateOperation(domain.Operation{ID: "op-judge", Params: inParams, Result: inResult}); err != nil {
		t.Fatalf("CreateOperation: %v", err)
	}
	inParams["tags"].([]string)[0] = "HACKED"
	inParams["resources"].([]any)[0].(map[string]any)["name"] = "HACKED"
	inParams["nested"].(map[string]any)["k"].([]any)[0] = "HACKED"
	inResult["endpoints"].([]string)[0] = "HACKED"
	inResult["links"].([]string)[0] = "HACKED"
	got := mustOp(s.GetOperation("op-judge"))
	if got.Params["tags"].([]string)[0] != "a" ||
		got.Params["resources"].([]any)[0].(map[string]any)["name"] != "db1" ||
		got.Params["nested"].(map[string]any)["k"].([]any)[0] != "v" ||
		got.Result["endpoints"].([]string)[0] != "e1" ||
		got.Result["links"].([]string)[0] != "l1" {
		t.Fatalf("CreateOperation разделяет входные map/slice с хранилищем: params=%#v result=%#v", got.Params, got.Result)
	}

	// (4) Resource.Params: вход и выход.
	resParams := map[string]any{"tags": []string{"prod"}, "limits": map[string]any{"conns": []any{10}}}
	r, err := s.CreateResource(domain.Resource{ID: "r-judge", ServiceID: "s-billing-api", GroupID: "g-billing", Type: domain.ResourcePostgres, Name: "db", Params: resParams})
	if err != nil {
		t.Fatalf("CreateResource: %v", err)
	}
	resParams["tags"].([]string)[0] = "HACKED"
	resParams["limits"].(map[string]any)["conns"].([]any)[0] = 99
	r.Params["tags"].([]string)[0] = "HACKED"
	r.Params["limits"].(map[string]any)["conns"].([]any)[0] = 99
	res, _ := s.GetResource("r-judge")
	if res.Params["tags"].([]string)[0] != "prod" || res.Params["limits"].(map[string]any)["conns"].([]any)[0] != 10 {
		t.Fatalf("Resource.Params разделяется с хранилищем: %#v", res.Params)
	}
}

// TestUpdateOperationSemantics — P2: nil Steps/Result/Params сохраняют прежние,
// не-nil (в т.ч. пустые) заменяют, Error заменяется всегда, конфликт ключа
// не меняет состояние.
func TestUpdateOperationSemantics(t *testing.T) {
	s := store.NewMemory()
	base := time.Date(2025, 6, 1, 10, 0, 0, 0, time.UTC)
	steps := []domain.OperationStep{
		{Name: "check_quota", Status: domain.StepDone},
		{Name: "create_vm", Status: domain.StepRunning},
	}
	params := map[string]any{"request": `{"type":"create_service"}`, "tags": []string{"a"}}
	result := map[string]any{"address": "10.10.0.9", "endpoints": []string{"http://10.10.0.9:8080"}}
	if _, err := s.CreateOperation(domain.Operation{
		ID: "op-s", IdempotencyKey: "key-s", GroupID: "g1", ServiceID: "s1", Type: "create_service",
		Status: domain.OpProvisioning, Steps: steps, Params: params, Result: result, Error: "transient",
		CreatedAt: base, UpdatedAt: base,
	}); err != nil {
		t.Fatalf("CreateOperation: %v", err)
	}

	// (1) Только статус: Steps/Result/Params сохраняются, Error очищается.
	if err := s.UpdateOperation(domain.Operation{ID: "op-s", Status: domain.OpActive}); err != nil {
		t.Fatalf("UpdateOperation(status-only): %v", err)
	}
	got := mustOp(s.GetOperation("op-s"))
	if got.Status != domain.OpActive || got.Error != "" {
		t.Fatalf("status/error = %q/%q, want active/empty", got.Status, got.Error)
	}
	if len(got.Steps) != 2 || got.Steps[1].Status != domain.StepRunning {
		t.Fatalf("Steps потеряны при обновлении только статуса: %+v", got.Steps)
	}
	if got.Result["address"] != "10.10.0.9" || got.Result["endpoints"].([]string)[0] != "http://10.10.0.9:8080" {
		t.Fatalf("Result потерян: %#v", got.Result)
	}
	if got.Params["request"] != `{"type":"create_service"}` || got.Params["tags"].([]string)[0] != "a" {
		t.Fatalf("Params потеряны: %#v", got.Params)
	}
	if got.IdempotencyKey != "key-s" || got.GroupID != "g1" || got.ServiceID != "s1" || got.Type != "create_service" {
		t.Fatalf("identity-поля потеряны: %+v", got)
	}
	if !got.CreatedAt.Equal(base) || !got.UpdatedAt.After(base) {
		t.Fatalf("timestamps: CreatedAt=%v UpdatedAt=%v", got.CreatedAt, got.UpdatedAt)
	}

	// (2) Error выставляется/заменяется, шаги не теряются.
	if err := s.UpdateOperation(domain.Operation{ID: "op-s", Status: domain.OpError, Error: "boom"}); err != nil {
		t.Fatalf("UpdateOperation(error): %v", err)
	}
	got = mustOp(s.GetOperation("op-s"))
	if got.Status != domain.OpError || got.Error != "boom" || len(got.Steps) != 2 {
		t.Fatalf("after error update: %+v", got)
	}

	// (3) Не-nil пустой Result очищает Result, Steps/Params сохраняются.
	if err := s.UpdateOperation(domain.Operation{ID: "op-s", Result: map[string]any{}}); err != nil {
		t.Fatalf("UpdateOperation(clear result): %v", err)
	}
	got = mustOp(s.GetOperation("op-s"))
	if got.Result == nil || len(got.Result) != 0 {
		t.Fatalf("Result не очищен не-nil пустой map: %#v", got.Result)
	}
	if len(got.Steps) != 2 || got.Params == nil {
		t.Fatalf("Steps/Params потеряны при очистке Result: steps=%d params=%#v", len(got.Steps), got.Params)
	}

	// (4) Явная замена Steps; nil Result/Params сохраняются; вход не разделяется.
	newSteps := []domain.OperationStep{{Name: "finalize", Status: domain.StepDone}}
	if err := s.UpdateOperation(domain.Operation{ID: "op-s", Steps: newSteps}); err != nil {
		t.Fatalf("UpdateOperation(steps): %v", err)
	}
	newSteps[0].Name = "HACKED"
	got = mustOp(s.GetOperation("op-s"))
	if len(got.Steps) != 1 || got.Steps[0].Name != "finalize" {
		t.Fatalf("Steps заменены/испорчены: %+v", got.Steps)
	}
	if got.Result == nil || len(got.Result) != 0 {
		t.Fatalf("Result не сохранился при nil: %#v", got.Result)
	}
	if got.Params == nil || got.Params["tags"].([]string)[0] != "a" {
		t.Fatalf("Params не сохранились при nil: %#v", got.Params)
	}

	// (5) Конфликт ключа: ErrConflict, состояние не меняется.
	if _, err := s.CreateOperation(domain.Operation{ID: "op-other", IdempotencyKey: "key-other"}); err != nil {
		t.Fatalf("CreateOperation(other): %v", err)
	}
	before := mustOp(s.GetOperation("op-s"))
	clash := domain.Operation{ID: "op-s", IdempotencyKey: "key-other", Status: domain.OpDeleted, Steps: []domain.OperationStep{{Name: "x"}}}
	if err := s.UpdateOperation(clash); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("UpdateOperation(key clash) err = %v, want ErrConflict", err)
	}
	afterClash := mustOp(s.GetOperation("op-s"))
	if afterClash.Status != before.Status || afterClash.IdempotencyKey != before.IdempotencyKey ||
		len(afterClash.Steps) != len(before.Steps) || afterClash.Steps[0].Name != before.Steps[0].Name {
		t.Fatalf("конфликт ключа изменил состояние: before=%+v after=%+v", before, afterClash)
	}

	// (6) Неизвестная операция → ErrNotFound.
	if err := s.UpdateOperation(domain.Operation{ID: "missing"}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("UpdateOperation(missing) err = %v, want ErrNotFound", err)
	}
}

// TestCreateVMReservesIPTight — P2: CreateVM бронирует IP в пуле, AllocateIP его
// не выдаёт, конфликты и идемпотентность по (serviceID, operationID).
func TestCreateVMReservesIPTight(t *testing.T) {
	s := store.NewMemory()
	if err := s.Seed(domain.SeedData{NetBoxPools: []domain.NetBoxPool{{ID: "pool", CIDR: "10.10.0.0/24"}}}); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	allocCount := func() int {
		a, err := s.ListNetBoxAllocations()
		if err != nil {
			t.Fatalf("ListNetBoxAllocations: %v", err)
		}
		return len(a)
	}
	allocByIP := func(ip string) (domain.NetBoxAllocation, bool) {
		a, _ := s.ListNetBoxAllocations()
		for _, x := range a {
			if x.IP == ip {
				return x, true
			}
		}
		return domain.NetBoxAllocation{}, false
	}

	// (1) CreateVM без AllocateIP → аллокация создаётся; AllocateIP по той же
	// паре возвращает её же; следующая операция получает .2.
	vm1, err := s.CreateVM(domain.VM{ServiceID: "s1", OperationID: "op1", Name: "vm-1", IP: "10.10.0.1"})
	if err != nil {
		t.Fatalf("CreateVM: %v", err)
	}
	a1, ok := allocByIP("10.10.0.1")
	if !ok {
		t.Fatal("CreateVM не забронировал 10.10.0.1")
	}
	if a1.PoolID != "pool" || a1.ServiceID != "s1" || a1.OperationID != "op1" {
		t.Fatalf("аллокация = %+v", a1)
	}
	idem, err := s.AllocateIP("pool", "s1", "op1")
	if err != nil || idem.ID != a1.ID || idem.IP != "10.10.0.1" {
		t.Fatalf("AllocateIP после CreateVM = %+v, %v, want existing %s", idem, err, a1.ID)
	}
	if n := allocCount(); n != 1 {
		t.Fatalf("allocations = %d, want 1", n)
	}
	next, err := s.AllocateIP("pool", "s2", "op2")
	if err != nil || next.IP != "10.10.0.2" {
		t.Fatalf("next AllocateIP = %+v, %v, want 10.10.0.2", next, err)
	}

	// (2) Чужой IP → ErrConflict, VM не создаётся.
	if _, err := s.CreateVM(domain.VM{ServiceID: "s3", OperationID: "op3", Name: "stealer", IP: "10.10.0.1"}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("CreateVM(занятый IP) err = %v, want ErrConflict", err)
	}
	if vms, _ := s.ListVMsByService("s3"); len(vms) != 0 {
		t.Fatalf("конфликтный CreateVM сохранил VM: %+v", vms)
	}

	// (3) AllocateIP-аллокация (.2 у s2/op2) переиспользуется CreateVM без дубля.
	if _, err := s.CreateVM(domain.VM{ServiceID: "s2", OperationID: "op2", Name: "vm-2", IP: "10.10.0.2"}); err != nil {
		t.Fatalf("CreateVM(IP своей операции): %v", err)
	}
	if n := allocCount(); n != 2 {
		t.Fatalf("CreateVM задублировал аллокацию: %d, want 2", n)
	}

	// (4) Свободный IP резервируется, AllocateIP его пропускает.
	if _, err := s.CreateVM(domain.VM{ServiceID: "s4", OperationID: "op4", Name: "vm-4", IP: "10.10.0.3"}); err != nil {
		t.Fatalf("CreateVM(.3): %v", err)
	}
	free, err := s.AllocateIP("pool", "s5", "op5")
	if err != nil || free.IP != "10.10.0.4" {
		t.Fatalf("AllocateIP после CreateVM(.3) = %+v, %v, want 10.10.0.4", free, err)
	}

	// (5) Внешний IP — без аллокации; пустой IP — тоже.
	nBefore := allocCount()
	if _, err := s.CreateVM(domain.VM{ServiceID: "s6", OperationID: "op6", Name: "ext", IP: "192.168.1.10"}); err != nil {
		t.Fatalf("CreateVM(внешний IP): %v", err)
	}
	if _, err := s.CreateVM(domain.VM{ServiceID: "s6", OperationID: "op6b", Name: "noip"}); err != nil {
		t.Fatalf("CreateVM(без IP): %v", err)
	}
	if n := allocCount(); n != nBefore {
		t.Fatalf("внешний/пустой IP создал аллокацию: %d → %d", nBefore, n)
	}

	_ = vm1
}

// TestCreateVMConcurrentIPReservation: гонка CreateVM за один IP из разных
// сервисов — ровно один успех, остальные ErrConflict, одна аллокация и одна VM.
func TestCreateVMConcurrentIPReservation(t *testing.T) {
	s := store.NewMemory()
	if err := s.Seed(domain.SeedData{NetBoxPools: []domain.NetBoxPool{{ID: "pool", CIDR: "10.10.0.0/24"}}}); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	const workers = 12
	var wg sync.WaitGroup
	var mu sync.Mutex
	okCount, conflictCount := 0, 0
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := s.CreateVM(domain.VM{
				ServiceID:   fmt.Sprintf("svc-%d", i),
				OperationID: fmt.Sprintf("op-%d", i),
				Name:        fmt.Sprintf("vm-%d", i),
				IP:          "10.10.0.10",
			})
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				okCount++
			case errors.Is(err, store.ErrConflict):
				conflictCount++
			default:
				t.Errorf("unexpected CreateVM err: %v", err)
			}
		}(i)
	}
	wg.Wait()
	if okCount != 1 || conflictCount != workers-1 {
		t.Fatalf("гонка CreateVM: ok=%d conflict=%d, want 1/%d", okCount, conflictCount, workers-1)
	}
	allocs, _ := s.ListNetBoxAllocations()
	if len(allocs) != 1 || allocs[0].IP != "10.10.0.10" {
		t.Fatalf("allocations после гонки = %+v, want одна на 10.10.0.10", allocs)
	}
	vmCount := 0
	for i := 0; i < workers; i++ {
		vms, _ := s.ListVMsByService(fmt.Sprintf("svc-%d", i))
		vmCount += len(vms)
	}
	if vmCount != 1 {
		t.Fatalf("VM после гонки = %d, want 1", vmCount)
	}
}

// TestVMUpdateDeleteSemantics — UpdateVM/DeleteVM: ErrNotFound, CreatedAt,
// DeleteVM не освобождает IP (освобождение — ReleaseIPsByService).
func TestVMUpdateDeleteSemantics(t *testing.T) {
	s := store.NewMemory()
	if err := s.Seed(domain.SeedData{NetBoxPools: []domain.NetBoxPool{{ID: "pool", CIDR: "10.10.0.0/24"}}}); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	vm, err := s.CreateVM(domain.VM{ServiceID: "svc", OperationID: "op", Name: "vm", IP: "10.10.0.1", Status: "running"})
	if err != nil {
		t.Fatalf("CreateVM: %v", err)
	}
	createdAt := vm.CreatedAt

	upd := vm
	upd.Status = "stopped"
	upd.CreatedAt = time.Time{}
	if err := s.UpdateVM(upd); err != nil {
		t.Fatalf("UpdateVM: %v", err)
	}
	vms, _ := s.ListVMsByService("svc")
	if len(vms) != 1 || vms[0].Status != "stopped" || !vms[0].CreatedAt.Equal(createdAt) {
		t.Fatalf("UpdateVM: %+v, CreatedAt want %v", vms, createdAt)
	}
	if err := s.UpdateVM(domain.VM{ID: "missing"}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("UpdateVM(missing) err = %v, want ErrNotFound", err)
	}

	allocCount := func() int {
		a, _ := s.ListNetBoxAllocations()
		return len(a)
	}
	if n := allocCount(); n != 1 {
		t.Fatalf("allocations before delete = %d, want 1", n)
	}
	if err := s.DeleteVM(vm.ID); err != nil {
		t.Fatalf("DeleteVM: %v", err)
	}
	if err := s.DeleteVM(vm.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("повторный DeleteVM err = %v, want ErrNotFound", err)
	}
	if n := allocCount(); n != 1 {
		t.Fatalf("DeleteVM не должен освобождать IP (это делает ReleaseIPsByService): allocations=%d", n)
	}
	if err := s.ReleaseIPsByService("svc"); err != nil {
		t.Fatalf("ReleaseIPsByService: %v", err)
	}
	if n := allocCount(); n != 0 {
		t.Fatalf("allocations после ReleaseIPsByService = %d, want 0", n)
	}
	// После освобождения .1 снова самый свободный.
	a, err := s.AllocateIP("pool", "other", "other-op")
	if err != nil || a.IP != "10.10.0.1" {
		t.Fatalf("AllocateIP после освобождения = %+v, %v, want 10.10.0.1", a, err)
	}
}

// TestSeedDuplicateVMIPAtomicAndAllocations: Seed с двумя VM на один IP из пула
// атомарно отклоняется (ErrConflict), состояние не меняется; SeedDemo резервирует
// .1–.4 и AllocateIP после seed даёт .5.
func TestSeedDuplicateVMIPAtomicAndAllocations(t *testing.T) {
	s := store.NewMemory()
	if err := s.Seed(domain.SeedData{
		Groups: []domain.Group{{ID: "g1", Name: "team-one", Slug: "team-one"}},
	}); err != nil {
		t.Fatalf("Seed(base): %v", err)
	}
	err := s.Seed(domain.SeedData{
		Groups:      []domain.Group{{ID: "g2", Name: "team-two", Slug: "team-two"}},
		NetBoxPools: []domain.NetBoxPool{{ID: "pool", CIDR: "10.10.0.0/24"}},
		VMs: []domain.VM{
			{ID: "v1", ServiceID: "s1", OperationID: "o1", IP: "10.10.0.1"},
			{ID: "v2", ServiceID: "s2", OperationID: "o2", IP: "10.10.0.1"},
		},
	})
	if !errors.Is(err, store.ErrConflict) {
		t.Fatalf("Seed(дубль IP у VM) err = %v, want ErrConflict", err)
	}
	// Состояние не изменилось: осталась прежняя группа g1, новый пул не появился.
	groups, _ := s.ListGroups()
	if len(groups) != 1 || groups[0].ID != "g1" {
		t.Fatalf("невалидный Seed изменил состояние: groups=%+v", groups)
	}
	if pools, _ := s.ListNetBoxPools(); len(pools) != 0 {
		t.Fatalf("невалидный Seed добавил пулы: %+v", pools)
	}

	// SeedDemo: 4 аллокации под VM, следующий AllocateIP = .5.
	sd := store.NewMemory()
	if err := store.SeedDemo(sd); err != nil {
		t.Fatalf("SeedDemo: %v", err)
	}
	allocs, _ := sd.ListNetBoxAllocations()
	if len(allocs) != 4 {
		t.Fatalf("allocations после SeedDemo = %d, want 4", len(allocs))
	}
	pools, _ := sd.ListNetBoxPools()
	if len(pools) != 1 {
		t.Fatalf("pools после SeedDemo = %d, want 1", len(pools))
	}
	fresh, err := sd.AllocateIP(pools[0].ID, "s-new", "op-new")
	if err != nil || fresh.IP != "10.10.0.5" {
		t.Fatalf("AllocateIP после SeedDemo = %+v, %v, want 10.10.0.5", fresh, err)
	}
}

func mustOp(op domain.Operation, err error) domain.Operation {
	if err != nil {
		panic(err)
	}
	return op
}

func mustList(ops []domain.Operation, err error) []domain.Operation {
	if err != nil {
		panic(err)
	}
	return ops
}

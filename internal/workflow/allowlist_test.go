package workflow

import (
	"context"
	"strings"
	"testing"
	"time"

	"gamma-iaas/internal/domain"
	"gamma-iaas/internal/store"
)

// TestCreateRejectsUnknownResourceType: workflow — последняя линия защиты от
// неизвестных типов ресурсов (allowlist: 4 managed + cpu/ram для расчёта VM).
func TestCreateRejectsUnknownResourceType(t *testing.T) {
	st := store.NewMemory()
	if err := store.SeedDemo(st); err != nil {
		t.Fatalf("SeedDemo: %v", err)
	}
	eng := New(Options{Store: st, StuckAfter: time.Minute, RunTimeout: 5 * time.Second})
	_, err := eng.Create(context.Background(), Request{
		GroupID:   "g-billing",
		Type:      TypeAddResource,
		ServiceID: "s-billing-api",
		Resources: []ResourceSpec{{Type: "firewall", Name: "fw"}},
	})
	if err == nil {
		t.Fatal("Create(unknown type): want error")
	}
	if !strings.Contains(err.Error(), "неизвестный тип") {
		t.Fatalf("err = %v, want ошибку про неизвестный тип", err)
	}
}

// TestDecodeRequestRejectsUnknownResourceType: при возобновлении операции
// (Run/Retry) Params повторно проверяются — неизвестный тип не проскочит.
func TestDecodeRequestRejectsUnknownResourceType(t *testing.T) {
	reqJSON := `{"group_id":"g-billing","type":"add_resource","service_id":"s-billing-api","resources":[{"type":"firewall","name":"fw"}]}`
	op := domain.Operation{
		ID:        "op-x",
		GroupID:   "g-billing",
		ServiceID: "s-billing-api",
		Type:      TypeAddResource,
		Params:    map[string]any{"request": reqJSON},
	}
	if _, err := decodeRequest(op); err == nil || !strings.Contains(err.Error(), "неизвестный тип") {
		t.Fatalf("decodeRequest(unknown type) err = %v, want ошибку про неизвестный тип", err)
	}
}

// TestCreateAllowsCPUAndRAM: cpu/ram допустимы (используются для расчёта VM).
func TestCreateAllowsCPUAndRAM(t *testing.T) {
	st := store.NewMemory()
	if err := store.SeedDemo(st); err != nil {
		t.Fatalf("SeedDemo: %v", err)
	}
	eng := New(Options{Store: st, StuckAfter: time.Minute, RunTimeout: 5 * time.Second})
	op, err := eng.Create(context.Background(), Request{
		GroupID:   "g-billing",
		Type:      TypeAddResource,
		ServiceID: "s-billing-worker",
		Resources: []ResourceSpec{{Type: "cpu", Name: "cores", Params: map[string]any{"cores": 2}}},
	})
	if err != nil {
		t.Fatalf("Create(cpu): %v", err)
	}
	if op.ID == "" {
		t.Fatal("Create(cpu): пустой ID операции")
	}
}

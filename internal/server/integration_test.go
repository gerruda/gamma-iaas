package server_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gamma-iaas/internal/domain"
	"gamma-iaas/internal/server"
	"gamma-iaas/internal/store"
	"gamma-iaas/internal/workflow"
)

// newIntegration собирает полноценный портал на memory-store + реальном
// workflow-движке (без сетевых/внешних зависимостей).
func newIntegration(t *testing.T) (*server.Server, store.Store) {
	t.Helper()
	st := store.NewMemory()
	if err := store.SeedDemo(st); err != nil {
		t.Fatalf("SeedDemo: %v", err)
	}
	engine := workflow.New(workflow.Options{
		Store:      st,
		StuckAfter: 5 * time.Minute,
		RunTimeout: 10 * time.Second,
	})
	return server.New(server.Options{Store: st, Engine: engine}), st
}

func itDo(h http.Handler, method, path, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
	var req *http.Request
	if body != "" {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

func itLogin(t *testing.T, srv *server.Server, login string) *http.Cookie {
	t.Helper()
	rr := itDo(srv.Handler(), "POST", "/api/login", `{"login":"`+login+`","password":"demo"}`, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("login %s: status=%d body=%s", login, rr.Code, rr.Body.String())
	}
	for _, c := range rr.Result().Cookies() {
		if c.Name == "gamma_session" {
			return c
		}
	}
	t.Fatalf("login %s: no session cookie", login)
	return nil
}

func waitOp(t *testing.T, st store.Store, id string) domain.Operation {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		op, err := st.GetOperation(id)
		if err != nil {
			t.Fatalf("GetOperation(%s): %v", id, err)
		}
		if op.Status == domain.OpActive || op.Status == domain.OpError || op.Status == domain.OpDeleted {
			return op
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("operation %s did not reach terminal status in time", id)
	return domain.Operation{}
}

// TestIntegrationRetrySeededOperation: seeded op-trading-risk (error на
// ansible_bootstrap) перезапускается через движок и становится active.
func TestIntegrationRetrySeededOperation(t *testing.T) {
	srv, st := newIntegration(t)
	cookie := itLogin(t, srv, "dev-trading")

	rr := itDo(srv.Handler(), "POST", "/api/operations/op-trading-risk/retry", "", cookie)
	if rr.Code != http.StatusOK {
		t.Fatalf("retry: status=%d body=%s", rr.Code, rr.Body.String())
	}
	var op domain.Operation
	if err := json.Unmarshal(rr.Body.Bytes(), &op); err != nil {
		t.Fatalf("decode op: %v", err)
	}
	if op.Status != domain.OpActive {
		t.Fatalf("after retry status=%q, want active (error=%q)", op.Status, op.Error)
	}
	for _, step := range op.Steps {
		if step.Status != domain.StepDone {
			t.Errorf("step %s status=%q, want done", step.Name, step.Status)
		}
	}
	addr, _ := op.Result["address"].(string)
	if !strings.Contains(addr, "10.10.0.4") {
		t.Fatalf("result.address=%q, want 10.10.0.4", addr)
	}
	svc, err := st.GetService("s-trading-risk")
	if err != nil {
		t.Fatalf("GetService: %v", err)
	}
	if svc.Status != domain.ServiceActive {
		t.Fatalf("service status=%q, want active", svc.Status)
	}
	// Без дублей: одна VM и одна аллокация .4.
	vms, _ := st.ListVMsByService("s-trading-risk")
	if len(vms) != 1 {
		t.Fatalf("vms=%d, want 1 (no duplicate on retry)", len(vms))
	}
	allocs, _ := st.ListNetBoxAllocations()
	count := 0
	for _, a := range allocs {
		if a.ServiceID == "s-trading-risk" && a.IP == "10.10.0.4" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("allocations for 10.10.0.4 = %d, want 1", count)
	}
}

// TestIntegrationOrderResource: заказ ресурса через REST создаёт операцию
// add_resource; после завершения ресурс появляется у сервиса.
func TestIntegrationOrderResource(t *testing.T) {
	srv, st := newIntegration(t)
	cookie := itLogin(t, srv, "dev-billing")

	body := `{"type":"memcached","name":"it-memcached"}`
	rr := itDo(srv.Handler(), "POST", "/api/services/s-billing-api/resources", body, cookie)
	if rr.Code != http.StatusAccepted {
		t.Fatalf("order: status=%d body=%s", rr.Code, rr.Body.String())
	}
	var created domain.Operation
	if err := json.Unmarshal(rr.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode: %v", err)
	}
	op := waitOp(t, st, created.ID)
	if op.Status != domain.OpActive {
		t.Fatalf("op status=%q error=%q, want active", op.Status, op.Error)
	}

	found := false
	res, _ := st.ListResourcesByService("s-billing-api")
	for _, r := range res {
		if r.Type == domain.ResourceMemcached && r.Name == "it-memcached" {
			found = true
		}
	}
	if !found {
		t.Fatalf("resource it-memcached not found among %d resources", len(res))
	}

	// Идемпотентность по Idempotency-Key: повтор не создаёт вторую операцию.
	reqA := httptest.NewRequest("POST", "/api/services/s-billing-api/resources", strings.NewReader(`{"type":"redis","name":"it-redis"}`))
	reqA.Header.Set("Content-Type", "application/json")
	reqA.Header.Set("Idempotency-Key", "integration-key-1")
	reqA.AddCookie(cookie)
	rrA := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rrA, reqA)
	reqB := httptest.NewRequest("POST", "/api/services/s-billing-api/resources", strings.NewReader(`{"type":"redis","name":"it-redis"}`))
	reqB.Header.Set("Content-Type", "application/json")
	reqB.Header.Set("Idempotency-Key", "integration-key-1")
	reqB.AddCookie(cookie)
	rrB := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rrB, reqB)
	var opA, opB domain.Operation
	_ = json.Unmarshal(rrA.Body.Bytes(), &opA)
	_ = json.Unmarshal(rrB.Body.Bytes(), &opB)
	if opA.ID == "" || opA.ID != opB.ID {
		t.Fatalf("idempotent submit returned different operations: %q vs %q", opA.ID, opB.ID)
	}
}

// TestIntegrationForeignForbidden: чужой сервис — 403 на управляющих ручках.
func TestIntegrationForeignForbidden(t *testing.T) {
	srv, _ := newIntegration(t)
	cookie := itLogin(t, srv, "dev-billing")

	if rr := itDo(srv.Handler(), "POST", "/api/services/s-trading-matching/resources", `{"type":"redis"}`, cookie); rr.Code != http.StatusForbidden {
		t.Fatalf("foreign order: status=%d, want 403", rr.Code)
	}
	if rr := itDo(srv.Handler(), "GET", "/api/services/s-trading-matching/etcd", "", cookie); rr.Code != http.StatusForbidden {
		t.Fatalf("foreign etcd: status=%d, want 403", rr.Code)
	}
}

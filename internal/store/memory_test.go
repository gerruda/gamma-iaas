package store

import (
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"gamma-iaas/internal/auth"
	"gamma-iaas/internal/domain"
)

// newSeededMemory — memory-хранилище с минимальными группами/пользователями для тестов.
func newSeededMemory(t *testing.T) Store {
	t.Helper()
	s := NewMemory()
	base := time.Date(2025, 1, 10, 12, 0, 0, 0, time.UTC)
	err := s.Seed(domain.SeedData{
		Groups: []domain.Group{
			{ID: "g1", Name: "team-one", Slug: "team-one", CreatedAt: base},
			{ID: "g2", Name: "team-two", Slug: "team-two", CreatedAt: base},
		},
		Users: []domain.User{
			{ID: "u1", Login: "alice", Name: "Alice"},
			{ID: "u2", Login: "bob", Name: "Bob"},
			{ID: "u3", Login: "carol", Name: "Carol"},
		},
		Memberships: []domain.Membership{
			{UserID: "u1", GroupID: "g1", Role: domain.RoleOwner},
			{UserID: "u2", GroupID: "g1", Role: domain.RoleMember},
			{UserID: "u3", GroupID: "g2", Role: domain.RoleOwner},
		},
	})
	if err != nil {
		t.Fatalf("Seed: %v", err)
	}
	return s
}

func TestMemoryUsersAndGroups(t *testing.T) {
	s := newSeededMemory(t)

	u, err := s.GetUserByLogin("alice")
	if err != nil || u.ID != "u1" || u.Name != "Alice" {
		t.Fatalf("GetUserByLogin(alice) = %+v, %v", u, err)
	}
	if _, err := s.GetUserByLogin("nobody"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetUserByLogin(unknown) err = %v, want ErrNotFound", err)
	}
	if u, err := s.GetUser("u2"); err != nil || u.Login != "bob" {
		t.Fatalf("GetUser(u2) = %+v, %v", u, err)
	}
	if _, err := s.GetUser("missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetUser(unknown) err = %v, want ErrNotFound", err)
	}

	users, err := s.ListUsers()
	if err != nil || len(users) != 3 {
		t.Fatalf("ListUsers() = %v, %v", users, err)
	}
	for i := 1; i < len(users); i++ {
		if users[i-1].Login > users[i].Login {
			t.Fatalf("ListUsers not sorted by login: %v", users)
		}
	}
	// Возвращаемые слайсы — копии: мутация не должна ломать хранилище.
	users[0].Login = "hacked"
	usersAgain, _ := s.ListUsers()
	if usersAgain[0].Login == "hacked" {
		t.Fatal("ListUsers returned slice aliasing internal state")
	}

	g, err := s.GetGroup("g1")
	if err != nil || g.Name != "team-one" {
		t.Fatalf("GetGroup(g1) = %+v, %v", g, err)
	}
	if _, err := s.GetGroup("nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetGroup(unknown) err = %v, want ErrNotFound", err)
	}
	groups, err := s.ListGroups()
	if err != nil || len(groups) != 2 {
		t.Fatalf("ListGroups() = %v, %v", groups, err)
	}
	groups[0].Name = "hacked"
	groupsAgain, _ := s.ListGroups()
	if groupsAgain[0].Name == "hacked" {
		t.Fatal("ListGroups returned slice aliasing internal state")
	}

	byUser, err := s.ListMembershipsByUser("u1")
	if err != nil || len(byUser) != 1 || byUser[0].GroupID != "g1" || byUser[0].Role != domain.RoleOwner {
		t.Fatalf("ListMembershipsByUser(u1) = %+v, %v", byUser, err)
	}
	byGroup, err := s.ListMembershipsByGroup("g1")
	if err != nil || len(byGroup) != 2 {
		t.Fatalf("ListMembershipsByGroup(g1) = %+v, %v", byGroup, err)
	}
	byGroup[0].Role = domain.RoleMember
	byGroupAgain, _ := s.ListMembershipsByGroup("g1")
	if byGroupAgain[0].Role != domain.RoleOwner {
		t.Fatal("ListMembershipsByGroup returned slice aliasing internal state")
	}
	if got, err := s.ListMembershipsByUser("nobody"); err != nil || len(got) != 0 {
		t.Fatalf("ListMembershipsByUser(unknown) = %+v, %v, want empty", got, err)
	}
}

func TestMemoryServicesCRUD(t *testing.T) {
	s := newSeededMemory(t)
	created := domain.Service{
		GroupID:    "g1",
		Name:       "Billing API",
		Slug:       "billing-api",
		ProtoFiles: []string{"billing.proto"},
		SettingsSchema: []domain.SettingSchema{
			{Key: "http.port", Type: domain.SettingInt, Default: "8080"},
		},
	}
	svc, err := s.CreateService(created)
	if err != nil {
		t.Fatalf("CreateService: %v", err)
	}
	if svc.ID == "" {
		t.Fatal("CreateService did not generate ID")
	}
	if svc.Status != domain.ServicePending {
		t.Fatalf("default status = %q, want %q", svc.Status, domain.ServicePending)
	}
	if svc.CreatedAt.IsZero() {
		t.Fatal("CreateService did not set CreatedAt")
	}

	// Повторный ID — конфликт.
	if _, err := s.CreateService(domain.Service{ID: svc.ID, Name: "dup"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate CreateService err = %v, want ErrConflict", err)
	}

	// Возвращённая карточка — копия (вложенные слайсы тоже).
	svc.ProtoFiles[0] = "evil.proto"
	svc.SettingsSchema[0].Key = "evil"
	got, err := s.GetService(svc.ID)
	if err != nil {
		t.Fatalf("GetService: %v", err)
	}
	if got.ProtoFiles[0] != "billing.proto" || got.SettingsSchema[0].Key != "http.port" {
		t.Fatalf("GetService returned aliased nested data: %+v", got)
	}
	if got.Name != "Billing API" {
		t.Fatalf("GetService name = %q", got.Name)
	}
	if _, err := s.GetService("missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetService(unknown) err = %v, want ErrNotFound", err)
	}

	if _, err := s.CreateService(domain.Service{ID: "s-second", GroupID: "g2", Name: "Second", Slug: "second"}); err != nil {
		t.Fatalf("CreateService(second): %v", err)
	}
	if err := s.UpdateService(domain.Service{ID: svc.ID, GroupID: "g1", Name: "Billing API v2", Slug: "billing-api", Status: domain.ServiceActive}); err != nil {
		t.Fatalf("UpdateService: %v", err)
	}
	got, _ = s.GetService(svc.ID)
	if got.Name != "Billing API v2" || got.Status != domain.ServiceActive {
		t.Fatalf("UpdateService not applied: %+v", got)
	}
	if !got.CreatedAt.Equal(svc.CreatedAt) {
		t.Fatalf("UpdateService changed CreatedAt: got %v, want %v", got.CreatedAt, svc.CreatedAt)
	}
	if err := s.UpdateService(domain.Service{ID: "missing"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("UpdateService(unknown) err = %v, want ErrNotFound", err)
	}

	all, err := s.ListServices()
	if err != nil || len(all) != 2 {
		t.Fatalf("ListServices() = %+v, %v", all, err)
	}
	for i := 1; i < len(all); i++ {
		if all[i-1].ID > all[i].ID {
			t.Fatalf("ListServices not sorted by ID: %+v", all)
		}
	}
	g1, err := s.ListServicesByGroup("g1")
	if err != nil || len(g1) != 1 || g1[0].ID != svc.ID {
		t.Fatalf("ListServicesByGroup(g1) = %+v, %v", g1, err)
	}
	if none, err := s.ListServicesByGroup("unknown"); err != nil || len(none) != 0 {
		t.Fatalf("ListServicesByGroup(unknown) = %+v, %v, want empty", none, err)
	}

	if err := s.DeleteService(svc.ID); err != nil {
		t.Fatalf("DeleteService: %v", err)
	}
	if _, err := s.GetService(svc.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetService after delete err = %v, want ErrNotFound", err)
	}
	if err := s.DeleteService(svc.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second DeleteService err = %v, want ErrNotFound", err)
	}
}

func TestMemoryQuotasAndResources(t *testing.T) {
	s := newSeededMemory(t)
	if _, err := s.GetQuota("g1", domain.ResourcePostgres); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetQuota(missing) err = %v, want ErrNotFound", err)
	}
	if err := s.SetQuota(domain.Quota{GroupID: "nope", ResourceType: domain.ResourcePostgres, Limit: 1}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SetQuota(unknown group) err = %v, want ErrNotFound", err)
	}
	if err := s.SetQuota(domain.Quota{GroupID: "g1", ResourceType: domain.ResourcePostgres, Limit: 5}); err != nil {
		t.Fatalf("SetQuota: %v", err)
	}
	if err := s.SetQuota(domain.Quota{GroupID: "g1", ResourceType: domain.ResourcePostgres, Limit: 7}); err != nil {
		t.Fatalf("SetQuota(update): %v", err)
	}
	if err := s.SetQuota(domain.Quota{GroupID: "g1", ResourceType: domain.ResourceRedis, Limit: 3}); err != nil {
		t.Fatalf("SetQuota(redis): %v", err)
	}
	q, err := s.GetQuota("g1", domain.ResourcePostgres)
	if err != nil || q.Limit != 7 {
		t.Fatalf("GetQuota = %+v, %v, want limit 7", q, err)
	}
	quotas, err := s.ListQuotas("g1")
	if err != nil || len(quotas) != 2 || quotas[0].ResourceType != domain.ResourcePostgres || quotas[1].ResourceType != domain.ResourceRedis {
		t.Fatalf("ListQuotas(g1) = %+v, %v", quotas, err)
	}
	if _, err := s.ListQuotas("nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ListQuotas(unknown) err = %v, want ErrNotFound", err)
	}

	// Сервис для привязки ресурсов.
	svc, err := s.CreateService(domain.Service{ID: "s1", GroupID: "g1", Name: "Svc", Slug: "svc"})
	if err != nil {
		t.Fatalf("CreateService: %v", err)
	}

	r1Params := map[string]any{
		"size":   "10Gi",
		"tags":   []string{"prod"},
		"limits": map[string]any{"conns": []any{10, 20}},
		"labels": map[string]string{"team": "billing"},
	}
	r1, err := s.CreateResource(domain.Resource{
		ID:        "r1",
		ServiceID: svc.ID,
		GroupID:   "g1",
		Type:      domain.ResourcePostgres,
		Name:      "db1",
		Params:    r1Params,
	})
	if err != nil {
		t.Fatalf("CreateResource: %v", err)
	}
	// Мутация входной map (в т.ч. вложенных слайсов/мап) не влияет на хранилище.
	r1Params["size"] = "HACKED"
	r1Params["tags"].([]string)[0] = "HACKED"
	r1Params["limits"].(map[string]any)["conns"].([]any)[0] = "HACKED"
	r1Params["labels"].(map[string]string)["team"] = "HACKED"
	if r1.Status != "active" {
		t.Fatalf("default resource status = %q, want active", r1.Status)
	}
	if r1.CreatedAt.IsZero() {
		t.Fatal("CreateResource did not set CreatedAt")
	}
	// Мутация возвращённой map (в т.ч. вложенных) не должна влиять на хранилище.
	r1.Params["size"] = "evil"
	got, err := s.GetResource("r1")
	if err != nil || got.Params["size"] != "10Gi" {
		t.Fatalf("GetResource = %+v, %v, want params size=10Gi", got, err)
	}
	if got.Params["tags"].([]string)[0] != "prod" ||
		got.Params["limits"].(map[string]any)["conns"].([]any)[0] != 10 ||
		got.Params["labels"].(map[string]string)["team"] != "billing" {
		t.Fatalf("GetResource returned aliased nested Params: %#v", got.Params)
	}
	got.Params["size"] = "evil-again"
	got.Params["tags"].([]string)[0] = "evil-tag"
	got.Params["limits"].(map[string]any)["conns"].([]any)[0] = "evil-conn"
	got.Params["labels"].(map[string]string)["team"] = "evil-team"
	gotAgain, _ := s.GetResource("r1")
	if gotAgain.Params["size"] != "10Gi" || gotAgain.Params["tags"].([]string)[0] != "prod" ||
		gotAgain.Params["limits"].(map[string]any)["conns"].([]any)[0] != 10 ||
		gotAgain.Params["labels"].(map[string]string)["team"] != "billing" {
		t.Fatalf("mutating returned Params corrupted store: %#v", gotAgain.Params)
	}
	if _, err := s.GetResource("missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetResource(unknown) err = %v, want ErrNotFound", err)
	}
	if _, err := s.CreateResource(domain.Resource{ID: "r1", ServiceID: svc.ID, GroupID: "g1", Type: domain.ResourcePostgres, Name: "dup"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate CreateResource err = %v, want ErrConflict", err)
	}

	// ID генерируется, GroupID выводится из сервиса.
	r2, err := s.CreateResource(domain.Resource{ServiceID: svc.ID, Type: domain.ResourcePostgres, Name: "db2"})
	if err != nil {
		t.Fatalf("CreateResource(gen): %v", err)
	}
	if r2.ID == "" || r2.GroupID != "g1" {
		t.Fatalf("CreateResource(gen) = %+v, want generated ID and derived GroupID", r2)
	}
	if _, err := s.CreateResource(domain.Resource{ID: "r3", ServiceID: svc.ID, GroupID: "g1", Type: domain.ResourcePostgres, Name: "db3"}); err != nil {
		t.Fatalf("CreateResource(r3): %v", err)
	}
	if _, err := s.CreateResource(domain.Resource{ID: "r4", ServiceID: svc.ID, GroupID: "g1", Type: domain.ResourceKafka, Name: "topic1"}); err != nil {
		t.Fatalf("CreateResource(r4): %v", err)
	}

	byService, err := s.ListResourcesByService(svc.ID)
	if err != nil || len(byService) != 4 {
		t.Fatalf("ListResourcesByService = %+v, %v", byService, err)
	}
	for i := 1; i < len(byService); i++ {
		if byService[i-1].ID > byService[i].ID {
			t.Fatalf("ListResourcesByService not sorted by ID: %+v", byService)
		}
	}
	byGroup, err := s.ListResourcesByGroup("g1")
	if err != nil || len(byGroup) != 4 {
		t.Fatalf("ListResourcesByGroup(g1) = %+v, %v", byGroup, err)
	}
	if other, err := s.ListResourcesByGroup("g2"); err != nil || len(other) != 0 {
		t.Fatalf("ListResourcesByGroup(g2) = %+v, %v, want empty", other, err)
	}

	count, err := s.CountResourcesByGroup("g1", domain.ResourcePostgres)
	if err != nil || count != 3 {
		t.Fatalf("CountResourcesByGroup(g1, postgres) = %d, %v, want 3", count, err)
	}
	if count, err := s.CountResourcesByGroup("g1", domain.ResourceKafka); err != nil || count != 1 {
		t.Fatalf("CountResourcesByGroup(g1, kafka) = %d, %v, want 1", count, err)
	}
	if count, err := s.CountResourcesByGroup("g2", domain.ResourcePostgres); err != nil || count != 0 {
		t.Fatalf("CountResourcesByGroup(g2, postgres) = %d, %v, want 0", count, err)
	}
	if _, err := s.CountResourcesByGroup("unknown", domain.ResourcePostgres); !errors.Is(err, ErrNotFound) {
		t.Fatalf("CountResourcesByGroup(unknown) err = %v, want ErrNotFound", err)
	}

	if err := s.DeleteResource("r4"); err != nil {
		t.Fatalf("DeleteResource: %v", err)
	}
	if _, err := s.GetResource("r4"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetResource after delete err = %v, want ErrNotFound", err)
	}
	if err := s.DeleteResource("r4"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second DeleteResource err = %v, want ErrNotFound", err)
	}
}

func TestMemoryOperations(t *testing.T) {
	s := newSeededMemory(t)
	t0 := time.Date(2025, 2, 1, 10, 0, 0, 0, time.UTC)

	inParams := map[string]any{
		"resources": []any{map[string]any{"type": "postgres_db", "name": "db1"}},
		"tags":      []string{"a", "b"},
	}
	inResult := map[string]any{
		"address":   "10.10.0.1",
		"endpoints": []string{"http://10.10.0.1:8080", "grpc://10.10.0.1:50051"},
		"links":     []string{"/api/services/s1"},
		"meta":      map[string]any{"nested": []any{"deep"}},
	}
	op1, err := s.CreateOperation(domain.Operation{
		ID:             "op-1",
		IdempotencyKey: "key-1",
		GroupID:        "g1",
		ServiceID:      "s1",
		Type:           "create_service",
		Steps:          []domain.OperationStep{{Name: "check_quota", Status: domain.StepDone}},
		Params:         inParams,
		Result:         inResult,
		CreatedAt:      t0,
		UpdatedAt:      t0,
	})
	if err != nil {
		t.Fatalf("CreateOperation: %v", err)
	}
	if op1.Status != domain.OpPending {
		t.Fatalf("default op status = %q, want pending", op1.Status)
	}
	// Входные map/slice не должны разделяться с хранилищем.
	inParams["tags"].([]string)[0] = "HACKED"
	inParams["resources"].([]any)[0].(map[string]any)["name"] = "HACKED"
	inResult["endpoints"].([]string)[0] = "HACKED"
	inResult["links"].([]string)[0] = "HACKED"
	inResult["meta"].(map[string]any)["nested"].([]any)[0] = "HACKED"

	// Уникальность idempotency_key.
	if _, err := s.CreateOperation(domain.Operation{ID: "op-dup", IdempotencyKey: "key-1", GroupID: "g1"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate idempotency key err = %v, want ErrConflict", err)
	}
	if _, err := s.CreateOperation(domain.Operation{ID: "op-1", IdempotencyKey: "key-other", GroupID: "g1"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate operation ID err = %v, want ErrConflict", err)
	}
	found, err := s.GetOperationByIdempotencyKey("key-1")
	if err != nil || found.ID != "op-1" {
		t.Fatalf("GetOperationByIdempotencyKey(key-1) = %+v, %v", found, err)
	}
	if _, err := s.GetOperationByIdempotencyKey("missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetOperationByIdempotencyKey(missing) err = %v, want ErrNotFound", err)
	}
	if _, err := s.GetOperationByIdempotencyKey(""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetOperationByIdempotencyKey(empty) err = %v, want ErrNotFound", err)
	}

	// Операции без ключа идемпотентности не конфликтуют между собой.
	opNoKey1, err := s.CreateOperation(domain.Operation{GroupID: "g1", ServiceID: "s1", Type: "add_resource", CreatedAt: t0.Add(time.Minute)})
	if err != nil || opNoKey1.ID == "" {
		t.Fatalf("CreateOperation(no key) = %+v, %v", opNoKey1, err)
	}
	if opNoKey1.CreatedAt.IsZero() || opNoKey1.UpdatedAt.IsZero() {
		t.Fatalf("CreateOperation did not fill timestamps: %+v", opNoKey1)
	}
	opNoKey2, err := s.CreateOperation(domain.Operation{GroupID: "g2", ServiceID: "s2", Type: "add_resource", Status: domain.OpActive, CreatedAt: t0.Add(2 * time.Minute)})
	if err != nil {
		t.Fatalf("CreateOperation(no key #2): %v", err)
	}

	// Копии: Steps/Params/Result и вложенные в map[string]any слайсы/мапы
	// не разделяются с хранилищем.
	op1.Steps[0].Name = "evil"
	op1.Result["address"] = "evil"
	op1.Result["endpoints"].([]string)[0] = "evil"
	op1.Params["tags"].([]string)[0] = "evil"
	got, err := s.GetOperation("op-1")
	if err != nil {
		t.Fatalf("GetOperation: %v", err)
	}
	if got.Steps[0].Name != "check_quota" || got.Result["address"] != "10.10.0.1" {
		t.Fatalf("GetOperation returned aliased nested data: %+v", got)
	}
	if got.Result["endpoints"].([]string)[0] != "http://10.10.0.1:8080" ||
		got.Result["links"].([]string)[0] != "/api/services/s1" ||
		got.Result["meta"].(map[string]any)["nested"].([]any)[0] != "deep" {
		t.Fatalf("GetOperation returned aliased nested Result: %#v", got.Result)
	}
	if got.Params["tags"].([]string)[0] != "a" ||
		got.Params["resources"].([]any)[0].(map[string]any)["name"] != "db1" {
		t.Fatalf("GetOperation returned aliased nested Params: %#v", got.Params)
	}
	got.Steps[0].Name = "evil-2"
	got.Result["address"] = "evil-2"
	got.Result["endpoints"].([]string)[0] = "evil-3"
	got.Result["links"].([]string)[0] = "evil-4"
	got.Result["meta"].(map[string]any)["nested"].([]any)[0] = "evil-5"
	got.Params["tags"].([]string)[0] = "evil-6"
	got.Params["resources"].([]any)[0].(map[string]any)["name"] = "evil-7"
	gotAgain, _ := s.GetOperation("op-1")
	if gotAgain.Steps[0].Name != "check_quota" || gotAgain.Result["address"] != "10.10.0.1" {
		t.Fatal("GetOperation returned data aliasing internal state")
	}
	if gotAgain.Result["endpoints"].([]string)[0] != "http://10.10.0.1:8080" ||
		gotAgain.Result["links"].([]string)[0] != "/api/services/s1" ||
		gotAgain.Result["meta"].(map[string]any)["nested"].([]any)[0] != "deep" {
		t.Fatalf("mutating returned Result corrupted store: %#v", gotAgain.Result)
	}
	if gotAgain.Params["tags"].([]string)[0] != "a" ||
		gotAgain.Params["resources"].([]any)[0].(map[string]any)["name"] != "db1" {
		t.Fatalf("mutating returned Params corrupted store: %#v", gotAgain.Params)
	}
	if _, err := s.GetOperation("missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetOperation(unknown) err = %v, want ErrNotFound", err)
	}

	// Update: статус, шаги, ключ.
	upd := gotAgain
	upd.Status = domain.OpActive
	upd.Steps = append(upd.Steps, domain.OperationStep{Name: "finalize", Status: domain.StepDone})
	upd.Result = map[string]any{"address": "10.10.0.1", "message": "ok"}
	upd.UpdatedAt = t0.Add(time.Hour)
	if err := s.UpdateOperation(upd); err != nil {
		t.Fatalf("UpdateOperation: %v", err)
	}
	after, _ := s.GetOperation("op-1")
	if after.Status != domain.OpActive || len(after.Steps) != 2 || after.Result["message"] != "ok" || !after.UpdatedAt.Equal(t0.Add(time.Hour)) {
		t.Fatalf("UpdateOperation not applied: %+v", after)
	}
	// Params не передан (nil) — сохранился прежний, причём как копия.
	if after.Params["tags"].([]string)[0] != "a" {
		t.Fatalf("UpdateOperation lost Params: %#v", after.Params)
	}
	if err := s.UpdateOperation(domain.Operation{ID: "missing"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("UpdateOperation(unknown) err = %v, want ErrNotFound", err)
	}
	// Смена ключа на уже занятый — конфликт.
	clash := after
	clash.IdempotencyKey = "key-1"
	if err := s.UpdateOperation(clash); err != nil {
		t.Fatalf("UpdateOperation(same key): %v", err)
	}
	if _, err := s.CreateOperation(domain.Operation{ID: "op-key2", IdempotencyKey: "key-2", GroupID: "g2"}); err != nil {
		t.Fatalf("CreateOperation(key-2): %v", err)
	}
	clash.IdempotencyKey = "key-2"
	if err := s.UpdateOperation(clash); !errors.Is(err, ErrConflict) {
		t.Fatalf("UpdateOperation(key clash) err = %v, want ErrConflict", err)
	}
	// Смена ключа на свободный: старый ключ освобождается.
	clash.IdempotencyKey = "key-3"
	if err := s.UpdateOperation(clash); err != nil {
		t.Fatalf("UpdateOperation(new key): %v", err)
	}
	if _, err := s.GetOperationByIdempotencyKey("key-1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("old idempotency key still resolves: %v", err)
	}
	if got, err := s.GetOperationByIdempotencyKey("key-3"); err != nil || got.ID != "op-1" {
		t.Fatalf("new idempotency key lookup = %+v, %v", got, err)
	}

	// Частичное обновление: пустые метаданные и nil Steps/Result/Params сохраняются.
	partial := domain.Operation{ID: "op-1", Status: domain.OpError, Error: "boom"}
	if err := s.UpdateOperation(partial); err != nil {
		t.Fatalf("UpdateOperation(partial): %v", err)
	}
	afterPartial, _ := s.GetOperation("op-1")
	if afterPartial.Status != domain.OpError || afterPartial.Error != "boom" {
		t.Fatalf("partial update status/error = %+v", afterPartial)
	}
	if afterPartial.IdempotencyKey != "key-3" || !afterPartial.CreatedAt.Equal(t0) {
		t.Fatalf("partial update lost identity fields: %+v", afterPartial)
	}
	if len(afterPartial.Steps) != 2 || afterPartial.Steps[1].Name != "finalize" {
		t.Fatalf("partial update lost Steps: %+v", afterPartial.Steps)
	}
	if afterPartial.Result == nil || afterPartial.Result["message"] != "ok" || afterPartial.Result["address"] != "10.10.0.1" {
		t.Fatalf("partial update lost Result: %#v", afterPartial.Result)
	}
	if afterPartial.Params["tags"].([]string)[0] != "a" {
		t.Fatalf("partial update lost Params: %#v", afterPartial.Params)
	}

	// Списки и фильтры (хронологически по CreatedAt).
	byGroup, err := s.ListOperationsByGroup("g1")
	if err != nil || len(byGroup) != 2 || byGroup[0].ID != "op-1" || byGroup[1].ID != opNoKey1.ID {
		t.Fatalf("ListOperationsByGroup(g1) = %+v, %v", byGroup, err)
	}
	byService, err := s.ListOperationsByService("s1")
	if err != nil || len(byService) != 2 {
		t.Fatalf("ListOperationsByService(s1) = %+v, %v", byService, err)
	}
	byStatus, err := s.ListOperationsByStatus(domain.OpError)
	if err != nil || len(byStatus) != 1 || byStatus[0].ID != "op-1" {
		t.Fatalf("ListOperationsByStatus(error) = %+v, %v", byStatus, err)
	}
	if active, err := s.ListOperationsByStatus(domain.OpActive); err != nil || len(active) != 1 || active[0].ID != opNoKey2.ID {
		t.Fatalf("ListOperationsByStatus(active) = %+v, %v", active, err)
	}
	if none, err := s.ListOperationsByStatus(domain.OpDeleted); err != nil || len(none) != 0 {
		t.Fatalf("ListOperationsByStatus(deleted) = %+v, %v, want empty", none, err)
	}
}

func TestMemoryPodsAndLogs(t *testing.T) {
	s := NewMemory()
	base := time.Date(2025, 3, 1, 9, 0, 0, 0, time.UTC)
	err := s.Seed(domain.SeedData{
		Pods: []domain.Pod{
			{ID: "p2", ServiceID: "s1", Name: "api-2", Status: "Running"},
			{ID: "p1", ServiceID: "s1", Name: "api-1", Status: "Running"},
			{ID: "p3", ServiceID: "s2", Name: "worker-1", Status: "Running"},
		},
		PodLogs: []domain.PodLog{
			{ID: "l1", PodID: "p1", TS: base, Level: "info", Message: "started", Source: "app"},
			{ID: "l2", PodID: "p1", TS: base.Add(time.Minute), Level: "error", Message: "boom", Source: "app"},
			{ID: "l3", PodID: "p1", TS: base.Add(2 * time.Minute), Level: "info", Message: "recovered", Source: "app"},
			{ID: "l4", PodID: "p1", TS: base.Add(3 * time.Minute), Level: "warn", Message: "slow", Source: "app"},
			{ID: "l5", PodID: "p2", TS: base.Add(time.Minute), Level: "info", Message: "hi", Source: "app"},
		},
	})
	if err != nil {
		t.Fatalf("Seed: %v", err)
	}

	pods, err := s.ListPodsByService("s1")
	if err != nil || len(pods) != 2 || pods[0].ID != "p1" || pods[1].ID != "p2" {
		t.Fatalf("ListPodsByService(s1) = %+v, %v", pods, err)
	}
	if pod, err := s.GetPod("p2"); err != nil || pod.Name != "api-2" {
		t.Fatalf("GetPod(p2) = %+v, %v", pod, err)
	}
	if _, err := s.GetPod("missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetPod(unknown) err = %v, want ErrNotFound", err)
	}
	if none, err := s.ListPodsByService("unknown"); err != nil || len(none) != 0 {
		t.Fatalf("ListPodsByService(unknown) = %+v, %v, want empty", none, err)
	}

	all, err := s.ListPodLogs("p1", "", time.Time{})
	if err != nil || len(all) != 4 {
		t.Fatalf("ListPodLogs(p1, all) = %+v, %v", all, err)
	}
	for i := 1; i < len(all); i++ {
		if all[i].TS.Before(all[i-1].TS) {
			t.Fatalf("ListPodLogs not sorted by TS: %+v", all)
		}
	}
	onlyErrors, err := s.ListPodLogs("p1", "error", time.Time{})
	if err != nil || len(onlyErrors) != 1 || onlyErrors[0].ID != "l2" {
		t.Fatalf("ListPodLogs(p1, error) = %+v, %v", onlyErrors, err)
	}
	since, err := s.ListPodLogs("p1", "", base.Add(time.Minute))
	if err != nil || len(since) != 3 || since[0].ID != "l2" {
		t.Fatalf("ListPodLogs(p1, since=+1m) = %+v, %v", since, err)
	}
	combo, err := s.ListPodLogs("p1", "warn", base.Add(time.Minute))
	if err != nil || len(combo) != 1 || combo[0].ID != "l4" {
		t.Fatalf("ListPodLogs(p1, warn, +1m) = %+v, %v", combo, err)
	}
	if none, err := s.ListPodLogs("unknown", "", time.Time{}); err != nil || len(none) != 0 {
		t.Fatalf("ListPodLogs(unknown) = %+v, %v, want empty", none, err)
	}
	// Копия слайса.
	all[0].Message = "evil"
	again, _ := s.ListPodLogs("p1", "", time.Time{})
	if again[0].Message == "evil" {
		t.Fatal("ListPodLogs returned slice aliasing internal state")
	}
}

func TestMemoryAllocateIP(t *testing.T) {
	s := NewMemory()
	err := s.Seed(domain.SeedData{
		NetBoxPools: []domain.NetBoxPool{
			{ID: "pool-main", CIDR: "10.10.0.0/24", Description: "main"},
			{ID: "pool-small", CIDR: "10.0.0.0/30", Description: "small"},
		},
	})
	if err != nil {
		t.Fatalf("Seed: %v", err)
	}

	pools, err := s.ListNetBoxPools()
	if err != nil || len(pools) != 2 || pools[0].ID != "pool-main" || pools[1].ID != "pool-small" {
		t.Fatalf("ListNetBoxPools() = %+v, %v", pools, err)
	}
	if _, err := s.AllocateIP("unknown", "s1", "op1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("AllocateIP(unknown pool) err = %v, want ErrNotFound", err)
	}

	a1, err := s.AllocateIP("pool-main", "s1", "op1")
	if err != nil {
		t.Fatalf("AllocateIP: %v", err)
	}
	if a1.IP != "10.10.0.1" || a1.PoolID != "pool-main" || a1.ServiceID != "s1" || a1.OperationID != "op1" {
		t.Fatalf("first alloc = %+v, want IP 10.10.0.1", a1)
	}
	if a1.ID == "" || a1.Status == "" || a1.CreatedAt.IsZero() {
		t.Fatalf("allocation missing fields: %+v", a1)
	}
	// Идемпотентность по (serviceID, operationID).
	a1Again, err := s.AllocateIP("pool-main", "s1", "op1")
	if err != nil || a1Again.IP != a1.IP || a1Again.ID != a1.ID {
		t.Fatalf("idempotent AllocateIP = %+v, %v, want same allocation %+v", a1Again, err, a1)
	}
	a2, err := s.AllocateIP("pool-main", "s2", "op1")
	if err != nil || a2.IP != "10.10.0.2" {
		t.Fatalf("second alloc = %+v, %v, want 10.10.0.2", a2, err)
	}
	a3, err := s.AllocateIP("pool-main", "s1", "op2")
	if err != nil || a3.IP != "10.10.0.3" {
		t.Fatalf("third alloc = %+v, %v, want 10.10.0.3", a3, err)
	}

	allocs, err := s.ListNetBoxAllocations()
	if err != nil || len(allocs) != 3 {
		t.Fatalf("ListNetBoxAllocations() = %+v, %v", allocs, err)
	}
	for i := 1; i < len(allocs); i++ {
		if allocs[i-1].IP > allocs[i].IP && len(allocs[i-1].IP) == len(allocs[i].IP) {
			t.Fatalf("ListNetBoxAllocations not sorted by IP: %+v", allocs)
		}
	}
	allocs[0].IP = "evil"
	allocsAgain, _ := s.ListNetBoxAllocations()
	if allocsAgain[0].IP == "evil" {
		t.Fatal("ListNetBoxAllocations returned slice aliasing internal state")
	}

	// Исчерпание пула: /30 → только .1 и .2 (без адреса сети и broadcast).
	b1, err := s.AllocateIP("pool-small", "s-small", "op-b1")
	if err != nil || b1.IP != "10.0.0.1" {
		t.Fatalf("small pool first = %+v, %v", b1, err)
	}
	b2, err := s.AllocateIP("pool-small", "s-small", "op-b2")
	if err != nil || b2.IP != "10.0.0.2" {
		t.Fatalf("small pool second = %+v, %v", b2, err)
	}
	if _, err := s.AllocateIP("pool-small", "s-small", "op-b3"); !errors.Is(err, ErrNoFreeIP) {
		t.Fatalf("AllocateIP on exhausted pool err = %v, want ErrNoFreeIP", err)
	}

	// Освобождение: IP снова доступен, идемпотентность сбрасывается.
	if err := s.ReleaseIPsByService("s2"); err != nil {
		t.Fatalf("ReleaseIPsByService: %v", err)
	}
	afterRelease, _ := s.ListNetBoxAllocations()
	if len(afterRelease) != 4 {
		t.Fatalf("after release allocations = %+v, want 4", afterRelease)
	}
	for _, a := range afterRelease {
		if a.ServiceID == "s2" {
			t.Fatalf("allocation of released service still present: %+v", a)
		}
	}
	// Свободный .2 — снова самый нижний свободный IP для нового запроса s2/op1.
	realloc, err := s.AllocateIP("pool-main", "s2", "op1")
	if err != nil || realloc.IP != "10.10.0.2" || realloc.ID == a2.ID {
		t.Fatalf("realloc after release = %+v, %v, want 10.10.0.2 with new ID", realloc, err)
	}
	if err := s.ReleaseIPsByService("unknown"); err != nil {
		t.Fatalf("ReleaseIPsByService(unknown) err = %v, want nil", err)
	}
}

func TestMemoryVMsDeploysAudit(t *testing.T) {
	s := newSeededMemory(t)
	now := time.Date(2025, 4, 1, 8, 0, 0, 0, time.UTC)

	vm, err := s.CreateVM(domain.VM{ServiceID: "s1", OperationID: "op1", Name: "vm-1", IP: "10.10.0.1", CPU: 2, RAM: 4, Provider: "vx", Status: "running"})
	if err != nil || vm.ID == "" || vm.CreatedAt.IsZero() {
		t.Fatalf("CreateVM = %+v, %v", vm, err)
	}
	if _, err := s.CreateVM(domain.VM{ID: vm.ID, ServiceID: "s1"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate CreateVM err = %v, want ErrConflict", err)
	}
	if _, err := s.CreateVM(domain.VM{ID: "vm-2", ServiceID: "s1", Name: "vm-2"}); err != nil {
		t.Fatalf("CreateVM(vm-2): %v", err)
	}
	if _, err := s.CreateVM(domain.VM{ID: "vm-3", ServiceID: "s2", Name: "vm-3"}); err != nil {
		t.Fatalf("CreateVM(vm-3): %v", err)
	}
	vms, err := s.ListVMsByService("s1")
	if err != nil || len(vms) != 2 || vms[0].ID > vms[1].ID {
		t.Fatalf("ListVMsByService(s1) = %+v, %v", vms, err)
	}
	if none, err := s.ListVMsByService("unknown"); err != nil || len(none) != 0 {
		t.Fatalf("ListVMsByService(unknown) = %+v, %v, want empty", none, err)
	}

	// UpdateVM: замена по ID, пустой CreatedAt сохраняется, ErrNotFound для чужого ID.
	upd := vm
	upd.Status = "stopped"
	upd.CPU = 8
	upd.CreatedAt = time.Time{} // должен сохраниться прежний
	if err := s.UpdateVM(upd); err != nil {
		t.Fatalf("UpdateVM: %v", err)
	}
	vms, err = s.ListVMsByService("s1")
	if err != nil || len(vms) != 2 {
		t.Fatalf("ListVMsByService after UpdateVM = %+v, %v", vms, err)
	}
	if vms[0].ID != vm.ID || vms[0].Status != "stopped" || vms[0].CPU != 8 || !vms[0].CreatedAt.Equal(vm.CreatedAt) {
		t.Fatalf("UpdateVM not applied or CreatedAt lost: %+v", vms[0])
	}
	if err := s.UpdateVM(domain.VM{ID: "missing"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("UpdateVM(unknown) err = %v, want ErrNotFound", err)
	}
	// DeleteVM: удаление по ID, повторное — ErrNotFound.
	if err := s.DeleteVM(vm.ID); err != nil {
		t.Fatalf("DeleteVM: %v", err)
	}
	if left, err := s.ListVMsByService("s1"); err != nil || len(left) != 1 || left[0].ID != "vm-2" {
		t.Fatalf("ListVMsByService after DeleteVM = %+v, %v, want only vm-2", left, err)
	}
	if err := s.DeleteVM(vm.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second DeleteVM err = %v, want ErrNotFound", err)
	}
	if err := s.UpdateVM(upd); !errors.Is(err, ErrNotFound) {
		t.Fatalf("UpdateVM(deleted) err = %v, want ErrNotFound", err)
	}

	dep, err := s.CreateDeploy(domain.Deploy{ServiceID: "s1", RepoURL: "https://gitlab/repo.git", Branch: "main", CommitSHA: "abc", Status: "success", Log: "ok", CreatedAt: now})
	if err != nil || dep.ID == "" || !dep.CreatedAt.Equal(now) {
		t.Fatalf("CreateDeploy = %+v, %v", dep, err)
	}
	if _, err := s.CreateDeploy(domain.Deploy{ID: dep.ID, ServiceID: "s1"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate CreateDeploy err = %v, want ErrConflict", err)
	}
	if _, err := s.CreateDeploy(domain.Deploy{ID: "dep-manual", ServiceID: "s1", CreatedAt: now.Add(time.Minute)}); err != nil {
		t.Fatalf("CreateDeploy(dep-manual): %v", err)
	}
	deps, err := s.ListDeploysByService("s1")
	if err != nil || len(deps) != 2 || deps[0].ID != dep.ID || deps[1].ID != "dep-manual" {
		t.Fatalf("ListDeploysByService(s1) = %+v, %v", deps, err)
	}

	if err := s.AppendAudit(domain.AuditLog{UserID: "u1", GroupID: "g1", Action: "login", Target: "u1", Detail: "ok", TS: now}); err != nil {
		t.Fatalf("AppendAudit: %v", err)
	}
	if err := s.AppendAudit(domain.AuditLog{ID: "aud-2", UserID: "u3", GroupID: "g2", Action: "service.create", Target: "s2", TS: now.Add(time.Minute)}); err != nil {
		t.Fatalf("AppendAudit(aud-2): %v", err)
	}
	if err := s.AppendAudit(domain.AuditLog{ID: "aud-1", GroupID: "g1", Action: "x"}); err != nil {
		t.Fatalf("AppendAudit(aud-1): %v", err)
	}
	if err := s.AppendAudit(domain.AuditLog{ID: "aud-2", GroupID: "g2"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate AppendAudit err = %v, want ErrConflict", err)
	}
	g1Audit, err := s.ListAudit("g1")
	if err != nil || len(g1Audit) != 2 {
		t.Fatalf("ListAudit(g1) = %+v, %v", g1Audit, err)
	}
	for i := 1; i < len(g1Audit); i++ {
		if g1Audit[i].TS.Before(g1Audit[i-1].TS) {
			t.Fatalf("ListAudit not sorted by TS: %+v", g1Audit)
		}
	}
	allAudit, err := s.ListAudit("")
	if err != nil || len(allAudit) != 3 {
		t.Fatalf("ListAudit(all) = %+v, %v, want 3", allAudit, err)
	}
	allAudit[0].Action = "evil"
	again, _ := s.ListAudit("")
	if again[0].Action == "evil" {
		t.Fatal("ListAudit returned slice aliasing internal state")
	}
}

func TestMemoryConcurrency(t *testing.T) {
	s := NewMemory()
	if err := s.Seed(domain.SeedData{
		NetBoxPools: []domain.NetBoxPool{{ID: "pool", CIDR: "10.10.0.0/24"}},
	}); err != nil {
		t.Fatalf("Seed: %v", err)
	}

	const workers = 20
	var wg sync.WaitGroup
	ips := make(chan string, workers)
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			a, err := s.AllocateIP("pool", "s1", "op-"+string(rune('a'+i)))
			if err != nil {
				errs <- err
				return
			}
			ips <- a.IP
		}(i)
	}
	wg.Wait()
	close(ips)
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent AllocateIP: %v", err)
	}
	seen := map[string]bool{}
	for ip := range ips {
		if seen[ip] {
			t.Fatalf("duplicate IP allocated concurrently: %s", ip)
		}
		seen[ip] = true
	}
	if len(seen) != workers {
		t.Fatalf("allocated %d IPs, want %d", len(seen), workers)
	}

	// Гонка за одним idempotency_key: ровно одна операция создаётся.
	var wg2 sync.WaitGroup
	var mu sync.Mutex
	okCount, conflictCount := 0, 0
	for i := 0; i < workers; i++ {
		wg2.Add(1)
		go func(i int) {
			defer wg2.Done()
			_, err := s.CreateOperation(domain.Operation{
				ID:             "op-race-" + string(rune('a'+i)),
				IdempotencyKey: "same-key",
				GroupID:        "g1",
				Type:           "create_service",
			})
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				okCount++
			case errors.Is(err, ErrConflict):
				conflictCount++
			default:
				t.Errorf("unexpected CreateOperation error: %v", err)
			}
		}(i)
	}
	wg2.Wait()
	if okCount != 1 || conflictCount != workers-1 {
		t.Fatalf("idempotency race: ok=%d conflict=%d, want 1/%d", okCount, conflictCount, workers-1)
	}
}

func TestSeedDemo(t *testing.T) {
	s := NewMemory()
	if err := SeedDemo(s); err != nil {
		t.Fatalf("SeedDemo: %v", err)
	}

	// Пользователи и пароль "demo".
	logins := []struct {
		login string
		admin bool
		group string
		role  domain.Role
	}{
		{"admin", true, "", ""},
		{"lead-billing", false, "team-billing", domain.RoleOwner},
		{"dev-billing", false, "team-billing", domain.RoleMember},
		{"lead-trading", false, "team-trading", domain.RoleOwner},
		{"dev-trading", false, "team-trading", domain.RoleMember},
	}
	users, err := s.ListUsers()
	if err != nil || len(users) != len(logins) {
		t.Fatalf("ListUsers = %+v, %v, want %d users", users, err, len(logins))
	}
	for _, want := range logins {
		u, err := s.GetUserByLogin(want.login)
		if err != nil {
			t.Fatalf("GetUserByLogin(%s): %v", want.login, err)
		}
		if u.IsAdmin != want.admin {
			t.Fatalf("user %s IsAdmin = %v, want %v", want.login, u.IsAdmin, want.admin)
		}
		if !auth.CheckPassword(u.PasswordHash, "demo") {
			t.Fatalf("user %s password hash does not match demo", want.login)
		}
		ms, err := s.ListMembershipsByUser(u.ID)
		if err != nil {
			t.Fatalf("ListMembershipsByUser(%s): %v", want.login, err)
		}
		if want.group == "" {
			if len(ms) != 0 {
				t.Fatalf("admin memberships = %+v, want none", ms)
			}
			continue
		}
		if len(ms) != 1 {
			t.Fatalf("user %s memberships = %+v, want 1", want.login, ms)
		}
		g, err := s.GetGroup(ms[0].GroupID)
		if err != nil || g.Name != want.group || g.Slug != want.group {
			t.Fatalf("user %s group = %+v, %v, want %s", want.login, g, err, want.group)
		}
		if ms[0].Role != want.role {
			t.Fatalf("user %s role = %q, want %q", want.login, ms[0].Role, want.role)
		}
	}

	groups, err := s.ListGroups()
	if err != nil || len(groups) != 2 {
		t.Fatalf("ListGroups = %+v, %v, want 2", groups, err)
	}

	// Сервисы.
	services, err := s.ListServices()
	if err != nil || len(services) != 4 {
		t.Fatalf("ListServices = %+v, %v, want 4", services, err)
	}
	bySlug := map[string]domain.Service{}
	for _, svc := range services {
		bySlug[svc.Slug] = svc
		if svc.RepoURL == "" || svc.DocsURL == "" || svc.GrafanaURL == "" {
			t.Errorf("service %s: пустые ссылки repo/docs/grafana: %+v", svc.Slug, svc)
		}
		if svc.EtcdPrefix == "" || len(svc.ProtoFiles) == 0 {
			t.Errorf("service %s: пустые etcd_prefix/proto_files: %+v", svc.Slug, svc)
		}
		if svc.Description == "" || svc.Name == "" {
			t.Errorf("service %s: пустые name/description", svc.Slug)
		}
		// Схема настроек должна покрывать все 7 типов.
		types := map[domain.SettingType]bool{}
		for _, f := range svc.SettingsSchema {
			types[f.Type] = true
			if f.Key == "" || f.Description == "" || f.Default == "" {
				t.Errorf("service %s: неполное поле схемы: %+v", svc.Slug, f)
			}
		}
		for _, st := range []domain.SettingType{
			domain.SettingString, domain.SettingInt, domain.SettingFloat, domain.SettingBool,
			domain.SettingJSON, domain.SettingDuration, domain.SettingSize,
		} {
			if !types[st] {
				t.Errorf("service %s: в settings_schema нет типа %q", svc.Slug, st)
			}
		}
	}
	for slug, groupName := range map[string]string{
		"billing-api":      "team-billing",
		"billing-worker":   "team-billing",
		"trading-matching": "team-trading",
		"trading-risk":     "team-trading",
	} {
		svc, ok := bySlug[slug]
		if !ok {
			t.Fatalf("нет сервиса %q", slug)
		}
		g, err := s.GetGroup(svc.GroupID)
		if err != nil || g.Name != groupName {
			t.Fatalf("сервис %s в группе %q (%v), want %q", slug, g.Name, err, groupName)
		}
	}
	if bySlug["billing-api"].Status != domain.ServiceActive {
		t.Errorf("billing-api status = %q, want active", bySlug["billing-api"].Status)
	}
	if bySlug["trading-risk"].Status != domain.ServiceError {
		t.Errorf("trading-risk status = %q, want error (демо retry)", bySlug["trading-risk"].Status)
	}
	if bySlug["billing-api"].EtcdPrefix != "/gamma/services/billing-api/config/" {
		t.Errorf("billing-api etcd prefix = %q", bySlug["billing-api"].EtcdPrefix)
	}

	// Ресурсы: состав из PLAN §14.
	resourceTypes := func(serviceID string) map[domain.ResourceType]bool {
		list, err := s.ListResourcesByService(serviceID)
		if err != nil {
			t.Fatalf("ListResourcesByService(%s): %v", serviceID, err)
		}
		out := map[domain.ResourceType]bool{}
		for _, r := range list {
			out[r.Type] = true
			if r.Name == "" || r.Status == "" || len(r.Params) == 0 {
				t.Errorf("resource %s: неполные поля: %+v", r.ID, r)
			}
			svc, _ := s.GetService(r.ServiceID)
			if r.GroupID != svc.GroupID {
				t.Errorf("resource %s group %q != service group %q", r.ID, r.GroupID, svc.GroupID)
			}
		}
		return out
	}
	for _, rt := range []domain.ResourceType{domain.ResourcePostgres, domain.ResourceKafka, domain.ResourceRedis} {
		if !resourceTypes(bySlug["billing-api"].ID)[rt] {
			t.Errorf("billing-api: нет ресурса типа %q", rt)
		}
	}
	if !resourceTypes(bySlug["trading-matching"].ID)[domain.ResourcePostgres] {
		t.Error("trading-matching: нет ресурса postgres_db")
	}
	if len(resourceTypes(bySlug["billing-worker"].ID)) == 0 {
		t.Error("billing-worker: нет ресурсов")
	}

	// Квоты.
	wantQuotas := map[domain.ResourceType]int{
		domain.ResourceCPU:       32,
		domain.ResourceRAM:       64,
		domain.ResourcePostgres:  5,
		domain.ResourceKafka:     10,
		domain.ResourceRedis:     3,
		domain.ResourceMemcached: 3,
	}
	for _, g := range groups {
		quotas, err := s.ListQuotas(g.ID)
		if err != nil || len(quotas) != len(wantQuotas) {
			t.Fatalf("ListQuotas(%s) = %+v, %v, want %d", g.ID, quotas, err, len(wantQuotas))
		}
		for rt, limit := range wantQuotas {
			q, err := s.GetQuota(g.ID, rt)
			if err != nil || q.Limit != limit {
				t.Errorf("group %s quota %s = %+v, %v, want %d", g.ID, rt, q, err, limit)
			}
		}
	}

	// Поды и логи на каждый сервис.
	totalLogs := 0
	levels := map[string]bool{}
	for _, svc := range services {
		pods, err := s.ListPodsByService(svc.ID)
		if err != nil || len(pods) == 0 {
			t.Fatalf("service %s: нет подов (%v)", svc.Slug, err)
		}
		for _, pod := range pods {
			if pod.Name == "" || pod.Namespace == "" || pod.Status == "" || pod.Image == "" {
				t.Errorf("pod %s: неполные поля: %+v", pod.ID, pod)
			}
			logs, err := s.ListPodLogs(pod.ID, "", time.Time{})
			if err != nil || len(logs) == 0 {
				t.Fatalf("pod %s: нет логов (%v)", pod.ID, err)
			}
			totalLogs += len(logs)
			for _, l := range logs {
				if l.Message == "" || l.Source == "" || l.TS.IsZero() {
					t.Errorf("log %s: неполные поля: %+v", l.ID, l)
				}
				levels[l.Level] = true
			}
		}
	}
	if totalLogs < 10 {
		t.Errorf("логов слишком мало: %d", totalLogs)
	}
	for _, lvl := range []string{"info", "warn", "error"} {
		if !levels[lvl] {
			t.Errorf("в логах нет уровня %q", lvl)
		}
	}

	// NetBox: пул 10.10.0.0/24 и аллокации под seeded VMs.
	pools, err := s.ListNetBoxPools()
	if err != nil || len(pools) != 1 || pools[0].CIDR != "10.10.0.0/24" {
		t.Fatalf("ListNetBoxPools = %+v, %v, want 10.10.0.0/24", pools, err)
	}
	allocs, err := s.ListNetBoxAllocations()
	if err != nil || len(allocs) != 4 {
		t.Fatalf("ListNetBoxAllocations = %+v, %v, want 4 (по VM)", allocs, err)
	}
	allocIPs := map[string]bool{}
	for _, a := range allocs {
		allocIPs[a.IP] = true
	}
	fresh, err := s.AllocateIP(pools[0].ID, "s-new", "op-new")
	if err != nil {
		t.Fatalf("AllocateIP after seed: %v", err)
	}
	if allocIPs[fresh.IP] {
		t.Fatalf("AllocateIP after seed выдал занятый IP %s", fresh.IP)
	}
	if fresh.IP != "10.10.0.5" {
		t.Errorf("AllocateIP after seed = %s, want 10.10.0.5 (детерминированно)", fresh.IP)
	}

	// Операции: active и error, идемпотентные ключи, отчёт в result.
	statuses := map[domain.OperationStatus]int{}
	keys := map[string]bool{}
	for _, svc := range services {
		svcOps, err := s.ListOperationsByService(svc.ID)
		if err != nil {
			t.Fatalf("ListOperationsByService(%s): %v", svc.Slug, err)
		}
		for _, op := range svcOps {
			statuses[op.Status]++
			if op.IdempotencyKey == "" {
				t.Errorf("operation %s: пустой idempotency_key", op.ID)
			}
			if keys[op.IdempotencyKey] {
				t.Errorf("дубликат idempotency_key %q", op.IdempotencyKey)
			}
			keys[op.IdempotencyKey] = true
			if got, err := s.GetOperationByIdempotencyKey(op.IdempotencyKey); err != nil || got.ID != op.ID {
				t.Errorf("GetOperationByIdempotencyKey(%q) = %+v, %v, want %s", op.IdempotencyKey, got, err, op.ID)
			}
			if len(op.Steps) == 0 {
				t.Errorf("operation %s: нет шагов", op.ID)
			}
			if op.GroupID == "" || op.Type == "" {
				t.Errorf("operation %s: пустые group_id/type: %+v", op.ID, op)
			}
			if op.Status == domain.OpActive {
				if op.Result == nil || op.Result["address"] == "" || op.Result["message"] == "" {
					t.Errorf("active operation %s: неполный отчёт result: %+v", op.ID, op.Result)
				}
			}
			if op.Status == domain.OpError && op.Error == "" {
				t.Errorf("error operation %s: пустой error", op.ID)
			}
		}
	}
	if statuses[domain.OpActive] == 0 || statuses[domain.OpError] == 0 {
		t.Errorf("операции seed: статусы = %+v, нужны active и error", statuses)
	}

	// VMs: по одной на сервис, IP из пула, совпадает с отчётом active-операции.
	for _, svc := range services {
		list, err := s.ListVMsByService(svc.ID)
		if err != nil || len(list) != 1 {
			t.Fatalf("ListVMsByService(%s) = %+v, %v, want 1", svc.Slug, list, err)
		}
		vm := list[0]
		if vm.IP == "" || vm.Provider == "" || vm.CPU <= 0 || vm.RAM <= 0 || vm.Status == "" || vm.OperationID == "" {
			t.Errorf("VM сервиса %s: неполные поля: %+v", svc.Slug, vm)
		}
		if !allocIPs[vm.IP] {
			t.Errorf("VM сервиса %s: IP %s не забронирован в NetBox-аллокациях", svc.Slug, vm.IP)
		}
	}

	// Деплои: у активных сервисов есть успешные деплои.
	for _, slug := range []string{"billing-api", "billing-worker", "trading-matching"} {
		deps, err := s.ListDeploysByService(bySlug[slug].ID)
		if err != nil || len(deps) == 0 {
			t.Fatalf("ListDeploysByService(%s) = %+v, %v, want >=1", slug, deps, err)
		}
		for _, d := range deps {
			if d.RepoURL == "" || d.Branch == "" || d.CommitSHA == "" || d.Status == "" || d.Log == "" {
				t.Errorf("deploy %s: неполные поля: %+v", d.ID, d)
			}
		}
	}

	// Аудит.
	audit, err := s.ListAudit("")
	if err != nil || len(audit) < 6 {
		t.Fatalf("ListAudit(all) = %d записей, %v, want >=6", len(audit), err)
	}
	for _, a := range audit {
		if a.UserID == "" || a.Action == "" || a.Target == "" || a.TS.IsZero() {
			t.Errorf("audit %s: неполные поля: %+v", a.ID, a)
		}
	}
	for _, g := range groups {
		list, err := s.ListAudit(g.ID)
		if err != nil || len(list) == 0 {
			t.Fatalf("ListAudit(%s) = %+v, %v, want непустой", g.ID, list, err)
		}
		for _, a := range list {
			if a.GroupID != g.ID {
				t.Errorf("ListAudit(%s) вернул запись чужой группы: %+v", g.ID, a)
			}
		}
	}

	// Повторный SeedDemo идемпотентен (Seed заменяет состояние).
	if err := SeedDemo(s); err != nil {
		t.Fatalf("повторный SeedDemo: %v", err)
	}
	servicesAgain, _ := s.ListServices()
	usersAgain, _ := s.ListUsers()
	if len(servicesAgain) != 4 || len(usersAgain) != len(logins) {
		t.Fatalf("после повторного SeedDemo: services=%d users=%d", len(servicesAgain), len(usersAgain))
	}
}

func TestMemorySeedReplacesState(t *testing.T) {
	s := newSeededMemory(t)
	if _, err := s.CreateService(domain.Service{ID: "custom", GroupID: "g1", Name: "Custom", Slug: "custom"}); err != nil {
		t.Fatalf("CreateService: %v", err)
	}
	if err := s.Seed(domain.SeedData{
		Groups: []domain.Group{{ID: "g9", Name: "team-nine", Slug: "team-nine"}},
	}); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	if _, err := s.GetService("custom"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Seed did not replace services: err = %v", err)
	}
	if _, err := s.GetUser("u1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Seed did not replace users: err = %v", err)
	}
	groups, _ := s.ListGroups()
	if len(groups) != 1 || groups[0].ID != "g9" {
		t.Fatalf("groups after Seed = %+v", groups)
	}

	// Некорректный seed не должен портить текущее состояние.
	err := s.Seed(domain.SeedData{
		Groups: []domain.Group{{ID: "g1"}, {ID: "g1"}},
	})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("Seed with duplicate group IDs err = %v, want ErrConflict", err)
	}
	if g, err := s.GetGroup("g9"); err != nil || g.Name != "team-nine" {
		t.Fatalf("failed Seed corrupted state: %+v, %v", g, err)
	}
}

func TestSeedDataConsistent(t *testing.T) {
	// Проверяем, что SeedDemo не оставляет битых ссылок между сущностями.
	s := NewMemory()
	if err := SeedDemo(s); err != nil {
		t.Fatalf("SeedDemo: %v", err)
	}
	services, _ := s.ListServices()
	for _, svc := range services {
		res, _ := s.ListResourcesByService(svc.ID)
		for _, r := range res {
			if r.GroupID != svc.GroupID {
				t.Errorf("resource %s: group mismatch", r.ID)
			}
			if _, err := s.GetService(r.ServiceID); err != nil {
				t.Errorf("resource %s: dangling service %s", r.ID, r.ServiceID)
			}
		}
		pods, _ := s.ListPodsByService(svc.ID)
		for _, p := range pods {
			if _, err := s.GetPod(p.ID); err != nil {
				t.Errorf("pod %s: dangling", p.ID)
			}
		}
		ops, _ := s.ListOperationsByService(svc.ID)
		for _, op := range ops {
			if _, err := s.GetGroup(op.GroupID); err != nil {
				t.Errorf("operation %s: dangling group %s", op.ID, op.GroupID)
			}
		}
	}
	seen := map[string]bool{}
	for _, op := range mustAllOps(t, s) {
		if seen[op.ID] {
			t.Errorf("duplicate operation id %s", op.ID)
		}
		seen[op.ID] = true
	}
	if len(seen) == 0 {
		t.Error("в seed нет операций")
	}
}

// mustAllOps собирает операции по всем сервисам.
func mustAllOps(t *testing.T, s Store) []domain.Operation {
	t.Helper()
	services, err := s.ListServices()
	if err != nil {
		t.Fatalf("ListServices: %v", err)
	}
	var out []domain.Operation
	for _, svc := range services {
		ops, err := s.ListOperationsByService(svc.ID)
		if err != nil {
			t.Fatalf("ListOperationsByService: %v", err)
		}
		out = append(out, ops...)
	}
	return out
}

func TestMemoryEmptyLists(t *testing.T) {
	s := NewMemory()
	checks := []struct {
		name string
		fn   func() (int, error)
	}{
		{"users", func() (int, error) { v, err := s.ListUsers(); return len(v), err }},
		{"groups", func() (int, error) { v, err := s.ListGroups(); return len(v), err }},
		{"services", func() (int, error) { v, err := s.ListServices(); return len(v), err }},
		{"pods", func() (int, error) { v, err := s.ListPodsByService("x"); return len(v), err }},
		{"operations", func() (int, error) { v, err := s.ListOperationsByGroup("x"); return len(v), err }},
		{"netbox pools", func() (int, error) { v, err := s.ListNetBoxPools(); return len(v), err }},
		{"allocations", func() (int, error) { v, err := s.ListNetBoxAllocations(); return len(v), err }},
		{"audit", func() (int, error) { v, err := s.ListAudit(""); return len(v), err }},
	}
	for _, c := range checks {
		if n, err := c.fn(); err != nil || n != 0 {
			t.Errorf("empty store %s = %d, %v, want 0, nil", c.name, n, err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

// TestMemoryZeroValues — проверяем, что пустые слайсы не nil (удобно для JSON API).
func TestMemoryZeroValues(t *testing.T) {
	s := NewMemory()
	if got, _ := s.ListServices(); got == nil || !reflect.DeepEqual(got, []domain.Service{}) {
		t.Errorf("ListServices on empty store = %#v, want empty non-nil slice", got)
	}
	if got, _ := s.ListPodLogs("p", "", time.Time{}); got == nil || !reflect.DeepEqual(got, []domain.PodLog{}) {
		t.Errorf("ListPodLogs on empty store = %#v, want empty non-nil slice", got)
	}
}

// makeDeepSrc — эталонная map для проверки глубокого клонирования.
func makeDeepSrc() map[string]any {
	return map[string]any{
		"str":     "s",
		"int":     42,
		"float":   1.5,
		"bool":    true,
		"nil":     nil,
		"strings": []string{"a", "b"},
		"anys":    []any{"x", map[string]any{"k": []any{"y"}}, []string{"z"}},
		"mapAny":  map[string]any{"k": []any{"v"}, "inner": map[string]any{"n": []string{"q"}}},
		"mapStr":  map[string]string{"k": "v"},
		"ints":    []int{1, 2},
		"floats":  []float64{1.5, 2.5},
		"bools":   []bool{true, false},
		"mapList": []map[string]any{{"k": []any{"v"}}},
	}
}

// TestCloneAnyMapDeep — рекурсивное копирование map[string]any: мутация копии
// на любом уровне вложенности не меняет исходник.
func TestCloneAnyMapDeep(t *testing.T) {
	src := makeDeepSrc()
	cp := cloneAnyMap(src)
	if !reflect.DeepEqual(cp, src) {
		t.Fatalf("cloneAnyMap != src:\n got %#v\nwant %#v", cp, src)
	}
	// Мутируем копию на всех уровнях.
	cp["str"] = "MUT"
	cp["strings"].([]string)[0] = "MUT"
	cp["anys"].([]any)[0] = "MUT"
	cp["anys"].([]any)[1].(map[string]any)["k"].([]any)[0] = "MUT"
	cp["anys"].([]any)[2].([]string)[0] = "MUT"
	cp["mapAny"].(map[string]any)["k"].([]any)[0] = "MUT"
	cp["mapAny"].(map[string]any)["inner"].(map[string]any)["n"].([]string)[0] = "MUT"
	cp["mapStr"].(map[string]string)["k"] = "MUT"
	cp["ints"].([]int)[0] = 99
	cp["floats"].([]float64)[0] = 99
	cp["bools"].([]bool)[0] = false
	cp["mapList"].([]map[string]any)[0]["k"].([]any)[0] = "MUT"

	if !reflect.DeepEqual(src, makeDeepSrc()) {
		t.Fatalf("mutating clone corrupted source:\n got %#v\nwant %#v", src, makeDeepSrc())
	}
	// nil map → nil; пустая map → пустая не-nil.
	if got := cloneAnyMap(nil); got != nil {
		t.Fatalf("cloneAnyMap(nil) = %#v, want nil", got)
	}
	if got := cloneAnyMap(map[string]any{}); got == nil || len(got) != 0 {
		t.Fatalf("cloneAnyMap(empty) = %#v, want empty non-nil map", got)
	}
}

// TestUpdateOperationPartialSemantics — nil Steps/Result/Params сохраняют прежние
// значения; не-nil (в т.ч. пустые) заменяют; Error заменяется всегда.
func TestUpdateOperationPartialSemantics(t *testing.T) {
	s := newSeededMemory(t)
	base := time.Date(2025, 5, 1, 12, 0, 0, 0, time.UTC)

	_, err := s.CreateOperation(domain.Operation{
		ID:             "op-part",
		IdempotencyKey: "part-key",
		GroupID:        "g1",
		ServiceID:      "s1",
		Type:           "create_service",
		Status:         domain.OpProvisioning,
		Steps: []domain.OperationStep{
			{Name: "check_quota", Status: domain.StepDone},
			{Name: "create_vm", Status: domain.StepRunning},
		},
		Params: map[string]any{"resources": []any{map[string]any{"type": "postgres_db"}}},
		Result: map[string]any{
			"address":   "10.10.0.9",
			"endpoints": []string{"http://10.10.0.9:8080"},
		},
		Error:     "transient",
		CreatedAt: base,
		UpdatedAt: base,
	})
	if err != nil {
		t.Fatalf("CreateOperation: %v", err)
	}

	// 1) Обновление только статуса: Steps/Result/Params сохраняются,
	// Error очищается пустой строкой, UpdatedAt обновляется.
	if err := s.UpdateOperation(domain.Operation{ID: "op-part", Status: domain.OpActive}); err != nil {
		t.Fatalf("UpdateOperation(status only): %v", err)
	}
	after, err := s.GetOperation("op-part")
	if err != nil {
		t.Fatalf("GetOperation: %v", err)
	}
	if after.Status != domain.OpActive {
		t.Fatalf("status = %q, want active", after.Status)
	}
	if after.Error != "" {
		t.Fatalf("Error = %q, want cleared by empty string", after.Error)
	}
	if len(after.Steps) != 2 || after.Steps[1].Name != "create_vm" || after.Steps[1].Status != domain.StepRunning {
		t.Fatalf("Steps lost on partial update: %+v", after.Steps)
	}
	if after.Result == nil || after.Result["address"] != "10.10.0.9" || after.Result["endpoints"].([]string)[0] != "http://10.10.0.9:8080" {
		t.Fatalf("Result lost on partial update: %#v", after.Result)
	}
	if after.Params == nil || after.Params["resources"].([]any)[0].(map[string]any)["type"] != "postgres_db" {
		t.Fatalf("Params lost on partial update: %#v", after.Params)
	}
	if after.IdempotencyKey != "part-key" || after.GroupID != "g1" || after.ServiceID != "s1" || after.Type != "create_service" {
		t.Fatalf("identity fields lost: %+v", after)
	}
	if !after.CreatedAt.Equal(base) || !after.UpdatedAt.After(base) {
		t.Fatalf("timestamps: CreatedAt=%v UpdatedAt=%v, want CreatedAt=%v and UpdatedAt>%v", after.CreatedAt, after.UpdatedAt, base, base)
	}

	// 2) Error выставляется и заменяется, шаги при этом не теряются.
	if err := s.UpdateOperation(domain.Operation{ID: "op-part", Status: domain.OpError, Error: "boom"}); err != nil {
		t.Fatalf("UpdateOperation(error): %v", err)
	}
	if got, _ := s.GetOperation("op-part"); got.Error != "boom" || got.Status != domain.OpError || len(got.Steps) != 2 {
		t.Fatalf("after error update: %+v", got)
	}
	if err := s.UpdateOperation(domain.Operation{ID: "op-part", Status: domain.OpError, Error: "boom2"}); err != nil {
		t.Fatalf("UpdateOperation(error replace): %v", err)
	}
	if got, _ := s.GetOperation("op-part"); got.Error != "boom2" {
		t.Fatalf("Error = %q, want boom2", got.Error)
	}

	// 3) Не-nil Steps заменяет; не-nil пустая Result очищает Result; Params сохраняется.
	if err := s.UpdateOperation(domain.Operation{
		ID:     "op-part",
		Steps:  []domain.OperationStep{{Name: "finalize", Status: domain.StepDone}},
		Result: map[string]any{},
	}); err != nil {
		t.Fatalf("UpdateOperation(replace steps/clear result): %v", err)
	}
	after, _ = s.GetOperation("op-part")
	if len(after.Steps) != 1 || after.Steps[0].Name != "finalize" {
		t.Fatalf("Steps not replaced: %+v", after.Steps)
	}
	if after.Result == nil || len(after.Result) != 0 {
		t.Fatalf("Result not cleared by empty non-nil map: %#v", after.Result)
	}
	if after.Params == nil {
		t.Fatalf("Params lost on update without Params")
	}
	if after.Status != domain.OpError {
		t.Fatalf("Status = %q, want preserved error", after.Status)
	}

	// 4) Явная замена Params; входная map не разделяется с хранилищем.
	newParams := map[string]any{"tags": []string{"x"}, "nested": map[string]any{"k": []any{"v"}}}
	if err := s.UpdateOperation(domain.Operation{ID: "op-part", Params: newParams}); err != nil {
		t.Fatalf("UpdateOperation(params): %v", err)
	}
	newParams["tags"].([]string)[0] = "HACKED"
	newParams["nested"].(map[string]any)["k"].([]any)[0] = "HACKED"
	after, _ = s.GetOperation("op-part")
	if after.Params["tags"].([]string)[0] != "x" || after.Params["nested"].(map[string]any)["k"].([]any)[0] != "v" {
		t.Fatalf("Params not deep-copied on update: %#v", after.Params)
	}
	if _, old := after.Params["resources"]; old {
		t.Fatalf("Params not replaced: %#v", after.Params)
	}
	// Нулевой Result/Steps в этом обновлении сохранились (nil → прежние).
	if after.Result == nil || len(after.Result) != 0 || len(after.Steps) != 1 {
		t.Fatalf("nil Steps/Result not preserved: steps=%+v result=%#v", after.Steps, after.Result)
	}
	// Мутация возвращённой Params не меняет хранилище.
	after.Params["tags"].([]string)[0] = "evil"
	again, _ := s.GetOperation("op-part")
	if again.Params["tags"].([]string)[0] != "x" {
		t.Fatalf("mutating returned Params corrupted store: %#v", again.Params)
	}
}

// TestCreateVMReservesIP — CreateVM синхронизируется с IP-пулом NetBox.
func TestCreateVMReservesIP(t *testing.T) {
	s := NewMemory()
	if err := s.Seed(domain.SeedData{
		NetBoxPools: []domain.NetBoxPool{
			{ID: "pool-main", CIDR: "10.10.0.0/24"},
			{ID: "pool-small", CIDR: "10.0.0.0/30"},
		},
	}); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	allocCount := func() int {
		t.Helper()
		allocs, err := s.ListNetBoxAllocations()
		if err != nil {
			t.Fatalf("ListNetBoxAllocations: %v", err)
		}
		return len(allocs)
	}
	allocByIP := func(ip string) (domain.NetBoxAllocation, bool) {
		t.Helper()
		allocs, err := s.ListNetBoxAllocations()
		if err != nil {
			t.Fatalf("ListNetBoxAllocations: %v", err)
		}
		for _, a := range allocs {
			if a.IP == ip {
				return a, true
			}
		}
		return domain.NetBoxAllocation{}, false
	}

	// 1) VM с IP из пула без предварительной аллокации → аллокация создаётся.
	vm1, err := s.CreateVM(domain.VM{ServiceID: "s1", OperationID: "op1", Name: "vm-1", IP: "10.10.0.1", Status: "running"})
	if err != nil {
		t.Fatalf("CreateVM(vm-1): %v", err)
	}
	a, ok := allocByIP("10.10.0.1")
	if !ok {
		t.Fatal("CreateVM did not reserve IP 10.10.0.1 in NetBox")
	}
	if a.PoolID != "pool-main" || a.ServiceID != "s1" || a.OperationID != "op1" || a.Status == "" || a.CreatedAt.IsZero() {
		t.Fatalf("reserved allocation = %+v", a)
	}
	if n := allocCount(); n != 1 {
		t.Fatalf("allocations = %d, want 1", n)
	}

	// 2) Штатный путь AllocateIP → CreateVM: AllocateIP возвращает ту же аллокацию.
	idem, err := s.AllocateIP("pool-main", "s1", "op1")
	if err != nil || idem.IP != "10.10.0.1" || idem.ID != a.ID {
		t.Fatalf("AllocateIP after CreateVM = %+v, %v, want existing alloc %s", idem, err, a.ID)
	}
	if n := allocCount(); n != 1 {
		t.Fatalf("AllocateIP duplicated allocation: %d", n)
	}
	// Следующая операция получает свободный .2.
	next, err := s.AllocateIP("pool-main", "s2", "op2")
	if err != nil || next.IP != "10.10.0.2" {
		t.Fatalf("next AllocateIP = %+v, %v, want 10.10.0.2", next, err)
	}

	// 3) Повторное создание VM с тем же IP и той же парой (service, operation) — ok.
	if _, err := s.CreateVM(domain.VM{ServiceID: "s1", OperationID: "op1", Name: "vm-1-retry", IP: "10.10.0.1"}); err != nil {
		t.Fatalf("CreateVM(same IP, same service/op): %v", err)
	}
	if n := allocCount(); n != 2 {
		t.Fatalf("allocations after idempotent CreateVM = %d, want 2", n)
	}

	// 4) Чужой IP → ErrConflict, VM не сохраняется.
	before, _ := s.ListVMsByService("s3")
	if _, err := s.CreateVM(domain.VM{ServiceID: "s3", OperationID: "op3", Name: "stealer", IP: "10.10.0.1"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("CreateVM(occupied IP) err = %v, want ErrConflict", err)
	}
	if after, _ := s.ListVMsByService("s3"); len(after) != len(before) {
		t.Fatalf("failed CreateVM stored a VM: %+v", after)
	}
	if a2, _ := allocByIP("10.10.0.1"); a2.ServiceID != "s1" {
		t.Fatalf("allocation ownership changed after conflict: %+v", a2)
	}

	// 5) Свободный IP из пула: CreateVM резервирует, AllocateIP его пропускает.
	if _, err := s.CreateVM(domain.VM{ServiceID: "s4", OperationID: "op4", Name: "vm-4", IP: "10.10.0.3"}); err != nil {
		t.Fatalf("CreateVM(vm-4, .3): %v", err)
	}
	free, err := s.AllocateIP("pool-main", "s5", "op5")
	if err != nil || free.IP != "10.10.0.4" {
		t.Fatalf("AllocateIP after reserved .3 = %+v, %v, want 10.10.0.4", free, err)
	}

	// 6) IP вне пулов — внешний адрес, аллокация не создаётся.
	nBefore := allocCount()
	if _, err := s.CreateVM(domain.VM{ServiceID: "s6", OperationID: "op6", Name: "vm-ext", IP: "192.168.1.10"}); err != nil {
		t.Fatalf("CreateVM(external IP): %v", err)
	}
	if n := allocCount(); n != nBefore {
		t.Fatalf("external IP created allocation: %d → %d", nBefore, n)
	}
	if _, ok := allocByIP("192.168.1.10"); ok {
		t.Fatal("external IP must not be reserved in pool")
	}
	if _, err := s.CreateVM(domain.VM{ServiceID: "s6", OperationID: "op6b", Name: "vm-noip"}); err != nil {
		t.Fatalf("CreateVM(empty IP): %v", err)
	}

	// 7) IP, уже выделенный AllocateIP этой же операции, принимается без дубля.
	if _, err := s.CreateVM(domain.VM{ServiceID: "s2", OperationID: "op2", Name: "vm-2", IP: "10.10.0.2"}); err != nil {
		t.Fatalf("CreateVM(allocated IP of same op): %v", err)
	}
	if n := allocCount(); n != nBefore {
		t.Fatalf("CreateVM duplicated allocation for allocated IP: %d → %d", nBefore, n)
	}

	// 8) Для операции уже выделен другой IP → ErrConflict.
	opAlloc, err := s.AllocateIP("pool-main", "s8", "op8")
	if err != nil {
		t.Fatalf("AllocateIP(s8/op8): %v", err)
	}
	otherIP := "10.10.0.99"
	if opAlloc.IP == otherIP {
		otherIP = "10.10.0.98"
	}
	freeBefore, _ := s.ListVMsByService("s8")
	if _, err := s.CreateVM(domain.VM{ServiceID: "s8", OperationID: "op8", Name: "vm-8", IP: otherIP}); !errors.Is(err, ErrConflict) {
		t.Fatalf("CreateVM(другой IP для той же операции) err = %v, want ErrConflict", err)
	}
	if after, _ := s.ListVMsByService("s8"); len(after) != len(freeBefore) {
		t.Fatalf("failed CreateVM stored a VM: %+v", after)
	}
	if _, ok := allocByIP(otherIP); ok {
		t.Fatalf("conflicting IP %s was reserved", otherIP)
	}
	// Тот же IP, что выделил AllocateIP, но другая операция → ErrConflict.
	if _, err := s.CreateVM(domain.VM{ServiceID: "s9", OperationID: "op9", Name: "stealer-2", IP: opAlloc.IP}); !errors.Is(err, ErrConflict) {
		t.Fatalf("CreateVM(IP чужой операции) err = %v, want ErrConflict", err)
	}
	// Малый пул /30: занятые .1 и .2 через CreateVM → AllocateIP исчерпан.
	if _, err := s.CreateVM(domain.VM{ServiceID: "sm1", OperationID: "opm1", Name: "vm-s1", IP: "10.0.0.1"}); err != nil {
		t.Fatalf("CreateVM(small .1): %v", err)
	}
	if _, err := s.CreateVM(domain.VM{ServiceID: "sm2", OperationID: "opm2", Name: "vm-s2", IP: "10.0.0.2"}); err != nil {
		t.Fatalf("CreateVM(small .2): %v", err)
	}
	if _, err := s.AllocateIP("pool-small", "sm3", "opm3"); !errors.Is(err, ErrNoFreeIP) {
		t.Fatalf("AllocateIP after CreateVM filled small pool err = %v, want ErrNoFreeIP", err)
	}
	_ = vm1
}

// TestListAllocationsNumericOrder — сортировка IP численная (.9 < .10), а не строковая.
func TestListAllocationsNumericOrder(t *testing.T) {
	s := NewMemory()
	if err := s.Seed(domain.SeedData{
		NetBoxPools: []domain.NetBoxPool{{ID: "pool", CIDR: "10.10.0.0/24"}},
	}); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	for i := 0; i < 12; i++ {
		if _, err := s.AllocateIP("pool", "s", string(rune('a'+i))); err != nil {
			t.Fatalf("AllocateIP #%d: %v", i, err)
		}
	}
	allocs, err := s.ListNetBoxAllocations()
	if err != nil || len(allocs) != 12 {
		t.Fatalf("ListNetBoxAllocations = %d, %v, want 12", len(allocs), err)
	}
	for i, a := range allocs {
		want := "10.10.0." + itoaTest(i+1)
		if a.IP != want {
			t.Fatalf("allocations[%d].IP = %q, want %q (численная сортировка)", i, a.IP, want)
		}
	}
}

// itoaTest — маленький помощник для ожидаемых IP в тесте.
func itoaTest(n int) string {
	if n < 10 {
		return string(rune('0' + n))
	}
	return string(rune('0'+n/10)) + string(rune('0'+n%10))
}

// TestSeedDeepCopy — seeded-операции: вложенные endpoints/links не разделяются с хранилищем.
func TestSeedDeepCopy(t *testing.T) {
	s := NewMemory()
	if err := SeedDemo(s); err != nil {
		t.Fatalf("SeedDemo: %v", err)
	}
	const (
		wantEndpoint = "http://10.10.0.1:8080"
		wantLink     = "/api/services/s-billing-api"
		wantAddress  = "10.10.0.1"
	)
	checkOriginal := func(t *testing.T, op domain.Operation) {
		t.Helper()
		if op.ID != "op-billing-api" {
			t.Fatalf("unexpected op %s", op.ID)
		}
		if got := op.Result["endpoints"].([]string)[0]; got != wantEndpoint {
			t.Fatalf("endpoints[0] = %q, want %q", got, wantEndpoint)
		}
		if got := op.Result["links"].([]string)[0]; got != wantLink {
			t.Fatalf("links[0] = %q, want %q", got, wantLink)
		}
		if got := op.Result["address"]; got != wantAddress {
			t.Fatalf("address = %v, want %s", got, wantAddress)
		}
	}

	// GetOperation: мутация вложенных слайсов и верхних ключей.
	op, err := s.GetOperation("op-billing-api")
	if err != nil {
		t.Fatalf("GetOperation: %v", err)
	}
	op.Result["endpoints"].([]string)[0] = "HACKED"
	op.Result["links"].([]string)[0] = "HACKED-LINK"
	op.Result["address"] = "HACKED-ADDR"
	op.Result["message"] = "HACKED-MSG"
	again, _ := s.GetOperation("op-billing-api")
	checkOriginal(t, again)
	if again.Result["message"] == "HACKED-MSG" {
		t.Fatal("mutating Result[message] corrupted store")
	}

	// ListOperationsByService: мутация вложенных слайсов у элемента списка.
	bySvc, err := s.ListOperationsByService("s-billing-api")
	if err != nil {
		t.Fatalf("ListOperationsByService: %v", err)
	}
	mutated := false
	for _, o := range bySvc {
		if o.ID == "op-billing-api" {
			o.Result["endpoints"].([]string)[0] = "HACKED-LIST"
			o.Result["links"].([]string)[0] = "HACKED-LIST"
			mutated = true
		}
	}
	if !mutated {
		t.Fatal("op-billing-api not found in ListOperationsByService")
	}
	if o, _ := s.GetOperation("op-billing-api"); true {
		checkOriginal(t, o)
	}

	// ListOperationsByGroup: то же самое.
	byGroup, err := s.ListOperationsByGroup("g-billing")
	if err != nil {
		t.Fatalf("ListOperationsByGroup: %v", err)
	}
	for _, o := range byGroup {
		if o.ID == "op-billing-api" {
			o.Result["endpoints"].([]string)[0] = "HACKED-GROUP"
			o.Result["links"].([]string)[0] = "HACKED-GROUP"
		}
	}
	if o, _ := s.GetOperation("op-billing-api"); true {
		checkOriginal(t, o)
	}

	// ListOperationsByStatus: то же самое.
	byStatus, err := s.ListOperationsByStatus(domain.OpActive)
	if err != nil {
		t.Fatalf("ListOperationsByStatus: %v", err)
	}
	for _, o := range byStatus {
		if o.ID == "op-billing-api" {
			o.Result["endpoints"].([]string)[0] = "HACKED-STATUS"
			o.Result["links"].([]string)[0] = "HACKED-STATUS"
		}
	}
	if o, _ := s.GetOperation("op-billing-api"); true {
		checkOriginal(t, o)
	}

	// GetOperationByIdempotencyKey: то же самое.
	byKey, err := s.GetOperationByIdempotencyKey("seed:create:billing-api")
	if err != nil {
		t.Fatalf("GetOperationByIdempotencyKey: %v", err)
	}
	byKey.Result["endpoints"].([]string)[0] = "HACKED-KEY"
	byKey.Result["links"].([]string)[0] = "HACKED-KEY"
	if o, _ := s.GetOperation("op-billing-api"); true {
		checkOriginal(t, o)
	}
}

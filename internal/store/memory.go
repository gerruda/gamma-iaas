package store

import (
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"gamma-iaas/internal/domain"
)

// ErrNoFreeIP — в пуле NetBox не осталось свободных адресов.
var ErrNoFreeIP = errors.New("no free IP in pool")

// Memory — потокобезопасная in-memory реализация Store (тесты и демо без внешних сервисов).
//
// Соглашения:
//   - списки возвращаются в детерминированном порядке (см. комментарии у методов);
//   - возвращаемые сущности — копии: мутация результата не меняет состояние хранилища;
//   - пустые CreatedAt/UpdatedAt заполняются текущим временем, пустые ID — генерируются;
//   - операции без idempotency_key (пустая строка) не участвуют в проверке уникальности.
type Memory struct {
	mu sync.RWMutex

	users       map[string]domain.User
	groups      map[string]domain.Group
	memberships []domain.Membership
	services    map[string]domain.Service
	quotas      map[quotaKey]domain.Quota
	resources   map[string]domain.Resource
	operations  map[string]domain.Operation
	opKeys      map[string]string // idempotency_key -> operation ID
	pods        map[string]domain.Pod
	podLogs     []domain.PodLog
	pools       map[string]domain.NetBoxPool
	allocations map[string]domain.NetBoxAllocation
	allocKeys   map[string]string // serviceID\x00operationID -> allocation ID
	vms         map[string]domain.VM
	deploys     map[string]domain.Deploy
	audit       []domain.AuditLog

	seq int // сквозной счётчик для генерации ID
}

type quotaKey struct {
	groupID string
	rt      domain.ResourceType
}

var _ Store = (*Memory)(nil)

// NewMemory создаёт пустое memory-хранилище.
func NewMemory() Store {
	return newMemory()
}

func newMemory() *Memory {
	return &Memory{
		users:       make(map[string]domain.User),
		groups:      make(map[string]domain.Group),
		services:    make(map[string]domain.Service),
		quotas:      make(map[quotaKey]domain.Quota),
		resources:   make(map[string]domain.Resource),
		operations:  make(map[string]domain.Operation),
		opKeys:      make(map[string]string),
		pods:        make(map[string]domain.Pod),
		pools:       make(map[string]domain.NetBoxPool),
		allocations: make(map[string]domain.NetBoxAllocation),
		allocKeys:   make(map[string]string),
		vms:         make(map[string]domain.VM),
		deploys:     make(map[string]domain.Deploy),
	}
}

// --- копирование (защита внутреннего состояния от внешних мутаций) ---

// cloneService копирует карточку вместе с вложенными слайсами.
func cloneService(s domain.Service) domain.Service {
	s.ProtoFiles = slices.Clone(s.ProtoFiles)
	s.SettingsSchema = slices.Clone(s.SettingsSchema)
	return s
}

// deepCopyAny рекурсивно копирует значение из map[string]any (Params/Result):
// вложенные map и слайсы не разделяются с хранилищем. Скаляры неизменяемы
// и возвращаются как есть; неизвестные типы тоже (их разделение безопасно,
// пока это значения-иммутабельные).
func deepCopyAny(v any) any {
	switch x := v.(type) {
	case map[string]any:
		return cloneAnyMap(x)
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = deepCopyAny(e)
		}
		return out
	case []string:
		return slices.Clone(x)
	case map[string]string:
		return maps.Clone(x)
	case []map[string]any:
		out := make([]map[string]any, len(x))
		for i, e := range x {
			out[i] = cloneAnyMap(e)
		}
		return out
	case []int:
		return slices.Clone(x)
	case []float64:
		return slices.Clone(x)
	case []bool:
		return slices.Clone(x)
	default:
		return v
	}
}

// cloneAnyMap возвращает глубокую копию map[string]any; nil → nil.
func cloneAnyMap(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = deepCopyAny(v)
	}
	return out
}

func cloneResource(r domain.Resource) domain.Resource {
	r.Params = cloneAnyMap(r.Params)
	return r
}

func cloneOperation(op domain.Operation) domain.Operation {
	op.Steps = slices.Clone(op.Steps)
	op.Params = cloneAnyMap(op.Params)
	op.Result = cloneAnyMap(op.Result)
	return op
}

// --- служебные помощники ---

// nextIDLocked генерирует уникальный ID вида "<prefix>-<n>".
// Вызывается под write-lock.
func (m *Memory) nextIDLocked(prefix string, taken func(string) bool) string {
	for {
		m.seq++
		id := fmt.Sprintf("%s-%d", prefix, m.seq)
		if !taken(id) {
			return id
		}
	}
}

func (m *Memory) serviceIDLocked() string {
	return m.nextIDLocked("svc", func(id string) bool { _, ok := m.services[id]; return ok })
}

func (m *Memory) resourceIDLocked() string {
	return m.nextIDLocked("res", func(id string) bool { _, ok := m.resources[id]; return ok })
}

func (m *Memory) operationIDLocked() string {
	return m.nextIDLocked("op", func(id string) bool { _, ok := m.operations[id]; return ok })
}

func (m *Memory) vmIDLocked() string {
	return m.nextIDLocked("vm", func(id string) bool { _, ok := m.vms[id]; return ok })
}

func (m *Memory) deployIDLocked() string {
	return m.nextIDLocked("dep", func(id string) bool { _, ok := m.deploys[id]; return ok })
}

func (m *Memory) auditIDLocked() string {
	exists := func(id string) bool {
		return slices.ContainsFunc(m.audit, func(a domain.AuditLog) bool { return a.ID == id })
	}
	return m.nextIDLocked("aud", exists)
}

func (m *Memory) allocationIDLocked() string {
	return m.nextIDLocked("alloc", func(id string) bool { _, ok := m.allocations[id]; return ok })
}

// allocKey — ключ идемпотентности AllocateIP: (serviceID, operationID).
func allocKey(serviceID, operationID string) string {
	return serviceID + "\x00" + operationID
}

// --- Пользователи и группы ---

// GetUserByLogin ищет пользователя по логину; ошибка ErrNotFound, если не найден.
func (m *Memory) GetUserByLogin(login string) (domain.User, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, u := range m.users {
		if u.Login == login {
			return u, nil
		}
	}
	return domain.User{}, ErrNotFound
}

func (m *Memory) GetUser(id string) (domain.User, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	u, ok := m.users[id]
	if !ok {
		return domain.User{}, ErrNotFound
	}
	return u, nil
}

// ListUsers возвращает пользователей, отсортированных по логину.
func (m *Memory) ListUsers() ([]domain.User, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]domain.User, 0, len(m.users))
	for _, u := range m.users {
		out = append(out, u)
	}
	slices.SortFunc(out, func(a, b domain.User) int {
		if c := strings.Compare(a.Login, b.Login); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out, nil
}

func (m *Memory) GetGroup(id string) (domain.Group, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	g, ok := m.groups[id]
	if !ok {
		return domain.Group{}, ErrNotFound
	}
	return g, nil
}

// ListGroups возвращает группы, отсортированные по ID.
func (m *Memory) ListGroups() ([]domain.Group, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]domain.Group, 0, len(m.groups))
	for _, g := range m.groups {
		out = append(out, g)
	}
	slices.SortFunc(out, func(a, b domain.Group) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

// ListMembershipsByUser возвращает членства пользователя в порядке добавления.
func (m *Memory) ListMembershipsByUser(userID string) ([]domain.Membership, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]domain.Membership, 0)
	for _, ms := range m.memberships {
		if ms.UserID == userID {
			out = append(out, ms)
		}
	}
	return out, nil
}

// ListMembershipsByGroup возвращает членства группы в порядке добавления.
func (m *Memory) ListMembershipsByGroup(groupID string) ([]domain.Membership, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]domain.Membership, 0)
	for _, ms := range m.memberships {
		if ms.GroupID == groupID {
			out = append(out, ms)
		}
	}
	return out, nil
}

// --- Сервисы ---

func (m *Memory) GetService(id string) (domain.Service, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	s, ok := m.services[id]
	if !ok {
		return domain.Service{}, ErrNotFound
	}
	return cloneService(s), nil
}

// ListServices возвращает все сервисы, отсортированные по ID.
func (m *Memory) ListServices() ([]domain.Service, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]domain.Service, 0, len(m.services))
	for _, s := range m.services {
		out = append(out, cloneService(s))
	}
	slices.SortFunc(out, func(a, b domain.Service) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

// ListServicesByGroup возвращает сервисы группы, отсортированные по ID.
func (m *Memory) ListServicesByGroup(groupID string) ([]domain.Service, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]domain.Service, 0)
	for _, s := range m.services {
		if s.GroupID == groupID {
			out = append(out, cloneService(s))
		}
	}
	slices.SortFunc(out, func(a, b domain.Service) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

// CreateService добавляет сервис. Пустой ID генерируется, пустой статус → pending,
// нулевой CreatedAt → now. Дубликат ID — ErrConflict.
func (m *Memory) CreateService(s domain.Service) (domain.Service, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s.ID == "" {
		s.ID = m.serviceIDLocked()
	}
	if _, exists := m.services[s.ID]; exists {
		return domain.Service{}, ErrConflict
	}
	if s.Status == "" {
		s.Status = domain.ServicePending
	}
	if s.CreatedAt.IsZero() {
		s.CreatedAt = time.Now().UTC()
	}
	stored := cloneService(s)
	m.services[s.ID] = stored
	return cloneService(stored), nil
}

// UpdateService заменяет карточку целиком. Нулевой CreatedAt сохраняется прежним.
// ErrNotFound, если сервиса нет.
func (m *Memory) UpdateService(s domain.Service) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	prev, ok := m.services[s.ID]
	if !ok {
		return ErrNotFound
	}
	if s.CreatedAt.IsZero() {
		s.CreatedAt = prev.CreatedAt
	}
	if s.Status == "" {
		s.Status = prev.Status
	}
	m.services[s.ID] = cloneService(s)
	return nil
}

// DeleteService удаляет сервис. Связанные сущности (ресурсы, поды, операции) не каскадируются:
// их жизненным циклом управляет workflow. ErrNotFound, если сервиса нет.
func (m *Memory) DeleteService(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.services[id]; !ok {
		return ErrNotFound
	}
	delete(m.services, id)
	return nil
}

// --- Квоты ---

// ListQuotas возвращает квоты группы, отсортированные по типу ресурса.
// ErrNotFound, если группы нет.
func (m *Memory) ListQuotas(groupID string) ([]domain.Quota, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if _, ok := m.groups[groupID]; !ok {
		return nil, ErrNotFound
	}
	out := make([]domain.Quota, 0)
	for _, q := range m.quotas {
		if q.GroupID == groupID {
			out = append(out, q)
		}
	}
	slices.SortFunc(out, func(a, b domain.Quota) int {
		return strings.Compare(string(a.ResourceType), string(b.ResourceType))
	})
	return out, nil
}

// GetQuota возвращает квоту группы по типу ресурса; ErrNotFound, если квоты (или группы) нет.
func (m *Memory) GetQuota(groupID string, rt domain.ResourceType) (domain.Quota, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	q, ok := m.quotas[quotaKey{groupID: groupID, rt: rt}]
	if !ok {
		return domain.Quota{}, ErrNotFound
	}
	return q, nil
}

// SetQuota создаёт или обновляет квоту группы. ErrNotFound, если группы нет.
func (m *Memory) SetQuota(q domain.Quota) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.groups[q.GroupID]; !ok {
		return ErrNotFound
	}
	m.quotas[quotaKey{groupID: q.GroupID, rt: q.ResourceType}] = q
	return nil
}

// --- Ресурсы ---

func (m *Memory) GetResource(id string) (domain.Resource, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	r, ok := m.resources[id]
	if !ok {
		return domain.Resource{}, ErrNotFound
	}
	return cloneResource(r), nil
}

func (m *Memory) ListResourcesByService(serviceID string) ([]domain.Resource, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]domain.Resource, 0)
	for _, r := range m.resources {
		if r.ServiceID == serviceID {
			out = append(out, cloneResource(r))
		}
	}
	slices.SortFunc(out, func(a, b domain.Resource) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

func (m *Memory) ListResourcesByGroup(groupID string) ([]domain.Resource, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]domain.Resource, 0)
	for _, r := range m.resources {
		if r.GroupID == groupID {
			out = append(out, cloneResource(r))
		}
	}
	slices.SortFunc(out, func(a, b domain.Resource) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

// CreateResource добавляет ресурс. Пустой ID генерируется; пустой GroupID выводится
// из сервиса (если сервис известен); пустой статус → "active"; нулевой CreatedAt → now.
// Дубликат ID — ErrConflict.
func (m *Memory) CreateResource(r domain.Resource) (domain.Resource, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r.ID == "" {
		r.ID = m.resourceIDLocked()
	}
	if _, exists := m.resources[r.ID]; exists {
		return domain.Resource{}, ErrConflict
	}
	if r.GroupID == "" && r.ServiceID != "" {
		if svc, ok := m.services[r.ServiceID]; ok {
			r.GroupID = svc.GroupID
		}
	}
	if r.Status == "" {
		r.Status = "active"
	}
	if r.CreatedAt.IsZero() {
		r.CreatedAt = time.Now().UTC()
	}
	stored := cloneResource(r)
	m.resources[r.ID] = stored
	return cloneResource(stored), nil
}

// DeleteResource удаляет ресурс; ErrNotFound, если его нет.
func (m *Memory) DeleteResource(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.resources[id]; !ok {
		return ErrNotFound
	}
	delete(m.resources, id)
	return nil
}

// CountResourcesByGroup считает ресурсы группы заданного типа (для проверки квот).
// ErrNotFound, если группы нет.
func (m *Memory) CountResourcesByGroup(groupID string, rt domain.ResourceType) (int, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if _, ok := m.groups[groupID]; !ok {
		return 0, ErrNotFound
	}
	n := 0
	for _, r := range m.resources {
		if r.GroupID == groupID && r.Type == rt {
			n++
		}
	}
	return n, nil
}

// --- Операции (workflow) ---

// sortOperations упорядочивает операции хронологически (CreatedAt, затем ID).
func sortOperations(ops []domain.Operation) {
	slices.SortFunc(ops, func(a, b domain.Operation) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
}

func (m *Memory) GetOperation(id string) (domain.Operation, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	op, ok := m.operations[id]
	if !ok {
		return domain.Operation{}, ErrNotFound
	}
	return cloneOperation(op), nil
}

// GetOperationByIdempotencyKey находит операцию по ключу идемпотентности.
// Пустой или неизвестный ключ → ErrNotFound.
func (m *Memory) GetOperationByIdempotencyKey(key string) (domain.Operation, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if key == "" {
		return domain.Operation{}, ErrNotFound
	}
	id, ok := m.opKeys[key]
	if !ok {
		return domain.Operation{}, ErrNotFound
	}
	op, ok := m.operations[id]
	if !ok {
		return domain.Operation{}, ErrNotFound
	}
	return cloneOperation(op), nil
}

func (m *Memory) ListOperationsByGroup(groupID string) ([]domain.Operation, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]domain.Operation, 0)
	for _, op := range m.operations {
		if op.GroupID == groupID {
			out = append(out, cloneOperation(op))
		}
	}
	sortOperations(out)
	return out, nil
}

func (m *Memory) ListOperationsByService(serviceID string) ([]domain.Operation, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]domain.Operation, 0)
	for _, op := range m.operations {
		if op.ServiceID == serviceID {
			out = append(out, cloneOperation(op))
		}
	}
	sortOperations(out)
	return out, nil
}

func (m *Memory) ListOperationsByStatus(status domain.OperationStatus) ([]domain.Operation, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]domain.Operation, 0)
	for _, op := range m.operations {
		if op.Status == status {
			out = append(out, cloneOperation(op))
		}
	}
	sortOperations(out)
	return out, nil
}

// CreateOperation создаёт операцию. Пустой ID генерируется, пустой статус → pending,
// нулевые CreatedAt/UpdatedAt → now. Дубликат ID или непустого idempotency_key → ErrConflict.
func (m *Memory) CreateOperation(op domain.Operation) (domain.Operation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if op.ID == "" {
		op.ID = m.operationIDLocked()
	}
	if _, exists := m.operations[op.ID]; exists {
		return domain.Operation{}, ErrConflict
	}
	if op.IdempotencyKey != "" {
		if _, exists := m.opKeys[op.IdempotencyKey]; exists {
			return domain.Operation{}, ErrConflict
		}
	}
	now := time.Now().UTC()
	if op.CreatedAt.IsZero() {
		op.CreatedAt = now
	}
	if op.UpdatedAt.IsZero() {
		op.UpdatedAt = op.CreatedAt
	}
	if op.Status == "" {
		op.Status = domain.OpPending
	}
	stored := cloneOperation(op)
	m.operations[op.ID] = stored
	if op.IdempotencyKey != "" {
		m.opKeys[op.IdempotencyKey] = op.ID
	}
	return cloneOperation(stored), nil
}

// UpdateOperation обновляет операцию с предсказуемой семантикой частичного
// обновления:
//   - nil Steps / nil Result / nil Params — сохранить прежние значения;
//     не-nil (в т.ч. пустые) слайс/map — заменить (пустые очищают поле);
//   - Error заменяется всегда (пустая строка очищает ошибку — удобно при retry);
//   - пустые IdempotencyKey, GroupID, ServiceID, Type, Status, CreatedAt
//     сохраняются из предыдущей версии;
//   - пустой UpdatedAt → now.
//
// ErrNotFound, если операции нет; ErrConflict, если новый ключ занят другой операцией.
func (m *Memory) UpdateOperation(op domain.Operation) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	prev, ok := m.operations[op.ID]
	if !ok {
		return ErrNotFound
	}
	// nil означает «не менять»: workflow часто обновляет только статус/шаг,
	// и потеря Steps/Result/Params была бы потерей данных операции.
	if op.Steps == nil {
		op.Steps = prev.Steps
	}
	if op.Result == nil {
		op.Result = prev.Result
	}
	if op.Params == nil {
		op.Params = prev.Params
	}
	if op.IdempotencyKey == "" {
		op.IdempotencyKey = prev.IdempotencyKey
	}
	if op.GroupID == "" {
		op.GroupID = prev.GroupID
	}
	if op.ServiceID == "" {
		op.ServiceID = prev.ServiceID
	}
	if op.Type == "" {
		op.Type = prev.Type
	}
	if op.Status == "" {
		op.Status = prev.Status
	}
	if op.CreatedAt.IsZero() {
		op.CreatedAt = prev.CreatedAt
	}
	if op.UpdatedAt.IsZero() {
		op.UpdatedAt = time.Now().UTC()
	}
	if op.IdempotencyKey != prev.IdempotencyKey {
		if op.IdempotencyKey != "" {
			if existingID, exists := m.opKeys[op.IdempotencyKey]; exists && existingID != op.ID {
				return ErrConflict
			}
			m.opKeys[op.IdempotencyKey] = op.ID
		}
		if prev.IdempotencyKey != "" {
			delete(m.opKeys, prev.IdempotencyKey)
		}
	}
	m.operations[op.ID] = cloneOperation(op)
	return nil
}

// --- Поды и логи (мок k8s) ---

// ListPodsByService возвращает поды сервиса, отсортированные по ID.
func (m *Memory) ListPodsByService(serviceID string) ([]domain.Pod, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]domain.Pod, 0)
	for _, p := range m.pods {
		if p.ServiceID == serviceID {
			out = append(out, p)
		}
	}
	slices.SortFunc(out, func(a, b domain.Pod) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

func (m *Memory) GetPod(id string) (domain.Pod, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	p, ok := m.pods[id]
	if !ok {
		return domain.Pod{}, ErrNotFound
	}
	return p, nil
}

// ListPodLogs возвращает логи пода с фильтрами:
//   - level == "" — любой уровень, иначе точное совпадение;
//   - since.IsZero() — без ограничения, иначе TS >= since (включительно).
//
// Логи отсортированы по времени (затем по ID). Неизвестный podID → пустой список.
func (m *Memory) ListPodLogs(podID, level string, since time.Time) ([]domain.PodLog, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]domain.PodLog, 0)
	for _, l := range m.podLogs {
		if l.PodID != podID {
			continue
		}
		if level != "" && l.Level != level {
			continue
		}
		if !since.IsZero() && l.TS.Before(since) {
			continue
		}
		out = append(out, l)
	}
	slices.SortFunc(out, func(a, b domain.PodLog) int {
		if c := a.TS.Compare(b.TS); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out, nil
}

// --- Моки инфраструктуры: NetBox ---

// ListNetBoxPools возвращает пулы, отсортированные по ID.
func (m *Memory) ListNetBoxPools() ([]domain.NetBoxPool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]domain.NetBoxPool, 0, len(m.pools))
	for _, p := range m.pools {
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b domain.NetBoxPool) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

// ListNetBoxAllocations возвращает аллокации, отсортированные по IP (численно), затем по ID.
func (m *Memory) ListNetBoxAllocations() ([]domain.NetBoxAllocation, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]domain.NetBoxAllocation, 0, len(m.allocations))
	for _, a := range m.allocations {
		out = append(out, a)
	}
	slices.SortFunc(out, func(a, b domain.NetBoxAllocation) int {
		if c := compareIP(a.IP, b.IP); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out, nil
}

// compareIP сравнивает IP-адреса численно; нераспознанные строки — лексикографически.
func compareIP(a, b string) int {
	ai, aerr := netip.ParseAddr(a)
	bi, berr := netip.ParseAddr(b)
	if aerr == nil && berr == nil {
		return ai.Compare(bi)
	}
	return strings.Compare(a, b)
}

// AllocateIP атомарно выдаёт свободный IP из пула.
//
// Правила:
//   - неизвестный пул → ErrNotFound;
//   - идемпотентность: если для пары (serviceID, operationID) IP уже выдавался
//     (и аллокация не освобождена) — возвращается та же аллокация;
//   - выбирается наименьший свободный адрес пула: для IPv4 начиная с .1 (адрес сети
//     и broadcast не выдаются, кроме /31 и /32); для IPv6 — начиная с первого
//     адреса после адреса сети;
//   - свободных адресов нет → ErrNoFreeIP.
func (m *Memory) AllocateIP(poolID, serviceID, operationID string) (domain.NetBoxAllocation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	pool, ok := m.pools[poolID]
	if !ok {
		return domain.NetBoxAllocation{}, ErrNotFound
	}
	key := allocKey(serviceID, operationID)
	if allocID, ok := m.allocKeys[key]; ok {
		if alloc, exists := m.allocations[allocID]; exists {
			return alloc, nil
		}
		// Индекс устарел (аллокации уже нет) — подчистим.
		delete(m.allocKeys, key)
	}

	first, last, err := poolRange(pool.CIDR)
	if err != nil {
		return domain.NetBoxAllocation{}, err
	}
	used := make(map[string]struct{})
	for _, a := range m.allocations {
		if a.PoolID == poolID {
			used[a.IP] = struct{}{}
		}
	}
	for ip := first; ip.IsValid() && ip.Compare(last) <= 0; ip = ip.Next() {
		if _, busy := used[ip.String()]; busy {
			continue
		}
		alloc := domain.NetBoxAllocation{
			ID:          m.allocationIDLocked(),
			PoolID:      poolID,
			IP:          ip.String(),
			ServiceID:   serviceID,
			OperationID: operationID,
			Status:      "allocated",
			CreatedAt:   time.Now().UTC(),
		}
		m.allocations[alloc.ID] = alloc
		m.allocKeys[key] = alloc.ID
		return alloc, nil
	}
	return domain.NetBoxAllocation{}, fmt.Errorf("%w: pool %s", ErrNoFreeIP, poolID)
}

// ReleaseIPsByService освобождает все IP сервиса (включая записи идемпотентности).
// Идемпотентна: для сервиса без аллокаций возвращает nil.
func (m *Memory) ReleaseIPsByService(serviceID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, alloc := range m.allocations {
		if alloc.ServiceID != serviceID {
			continue
		}
		delete(m.allocations, id)
		key := allocKey(alloc.ServiceID, alloc.OperationID)
		if m.allocKeys[key] == id {
			delete(m.allocKeys, key)
		}
	}
	return nil
}

// poolRange вычисляет первый и последний выдаваемый адрес пула.
func poolRange(cidr string) (first, last netip.Addr, err error) {
	p, err := netip.ParsePrefix(strings.TrimSpace(cidr))
	if err != nil {
		return netip.Addr{}, netip.Addr{}, fmt.Errorf("invalid pool CIDR %q: %w", cidr, err)
	}
	p = p.Masked()
	first = p.Addr()
	last = prefixLastAddr(p)
	if first.Is4() {
		if p.Bits() < 31 { // /31 и /32 — особые случаи RFC 3021: без сети/broadcast
			first = first.Next()
			last = last.Prev()
		}
	} else if p.Bits() < 128 { // IPv6: исключаем только адрес сети
		first = first.Next()
	}
	if !first.IsValid() || !last.IsValid() || first.Compare(last) > 0 {
		return netip.Addr{}, netip.Addr{}, fmt.Errorf("pool CIDR %q has no usable addresses", cidr)
	}
	return first, last, nil
}

// prefixLastAddr возвращает последний адрес подсети (все host-биты = 1).
func prefixLastAddr(p netip.Prefix) netip.Addr {
	addr := p.Addr()
	bits := p.Bits()
	if addr.Is4() {
		a4 := addr.As4()
		for i := bits; i < 32; i++ {
			a4[i/8] |= 1 << (7 - i%8)
		}
		return netip.AddrFrom4(a4)
	}
	a16 := addr.As16()
	for i := bits; i < 128; i++ {
		a16[i/8] |= 1 << (7 - i%8)
	}
	return netip.AddrFrom16(a16)
}

// --- Моки инфраструктуры: VMs и деплои ---

// ListVMsByService возвращает VM сервиса, отсортированные по ID.
func (m *Memory) ListVMsByService(serviceID string) ([]domain.VM, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]domain.VM, 0)
	for _, vm := range m.vms {
		if vm.ServiceID == serviceID {
			out = append(out, vm)
		}
	}
	slices.SortFunc(out, func(a, b domain.VM) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

// reserveIPLocked проверяет/резервирует IP виртуалки в пуле NetBox.
// Вызывается под write-lock. Правила:
//   - пустой (или нераспознаваемый) IP — аллокация не нужна;
//   - IP уже занят аллокацией: допустимо, только если аллокация принадлежит
//     той же паре (serviceID, operationID), иначе ErrConflict;
//   - IP свободен и входит в пул: создаётся аллокация, привязанная к
//     (serviceID, operationID); если для этой пары уже есть другая аллокация
//     (AllocateIP ранее выдал иной IP) — ErrConflict;
//   - IP не входит ни в один пул — внешний адрес, аллокация не создаётся.
func (m *Memory) reserveIPLocked(vm domain.VM, createdAt time.Time) error {
	if vm.IP == "" {
		return nil
	}
	addr, err := netip.ParseAddr(vm.IP)
	if err != nil {
		return nil // невалидный IP не может принадлежать пулу — внешний адрес
	}
	for _, a := range m.allocations {
		if a.IP != vm.IP {
			continue
		}
		if a.ServiceID == vm.ServiceID && a.OperationID == vm.OperationID {
			return nil // та же операция — уже забронировано
		}
		return fmt.Errorf("%w: IP %s уже занят (service %s, operation %s)", ErrConflict, vm.IP, a.ServiceID, a.OperationID)
	}
	poolID, ok := m.poolByIPLocked(addr)
	if !ok {
		return nil // внешний адрес
	}
	key := allocKey(vm.ServiceID, vm.OperationID)
	if existingID, exists := m.allocKeys[key]; exists {
		if _, still := m.allocations[existingID]; still {
			return fmt.Errorf("%w: для service %s / operation %s уже выделен другой IP (аллокация %s)", ErrConflict, vm.ServiceID, vm.OperationID, existingID)
		}
		delete(m.allocKeys, key) // устаревшая запись индекса
	}
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}
	alloc := domain.NetBoxAllocation{
		ID:          m.allocationIDLocked(),
		PoolID:      poolID,
		IP:          vm.IP,
		ServiceID:   vm.ServiceID,
		OperationID: vm.OperationID,
		Status:      "allocated",
		CreatedAt:   createdAt,
	}
	m.allocations[alloc.ID] = alloc
	if vm.OperationID != "" {
		m.allocKeys[key] = alloc.ID
	}
	return nil
}

// poolByIPLocked ищет пул, содержащий addr (пулы обходятся в порядке ID).
func (m *Memory) poolByIPLocked(addr netip.Addr) (string, bool) {
	ids := make([]string, 0, len(m.pools))
	for id := range m.pools {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		p := m.pools[id]
		prefix, err := netip.ParsePrefix(strings.TrimSpace(p.CIDR))
		if err == nil && prefix.Contains(addr) {
			return id, true
		}
	}
	return "", false
}

// CreateVM добавляет VM. Пустой ID генерируется, нулевой CreatedAt → now.
// Дубликат ID — ErrConflict.
//
// IP-пул: если vm.IP задан и входит в пул NetBox, адрес резервируется
// (аллокация привязывается к serviceID/operationID, см. reserveIPLocked).
// Повторное создание VM с тем же IP допустимо только для той же пары
// (serviceID, operationID); занятый чужим IP или IP, конфликтующий с ранее
// выделенным этой операции, — ErrConflict. Внешний IP (вне пулов)
// сохраняется без аллокации.
func (m *Memory) CreateVM(vm domain.VM) (domain.VM, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if vm.ID == "" {
		vm.ID = m.vmIDLocked()
	}
	if _, exists := m.vms[vm.ID]; exists {
		return domain.VM{}, ErrConflict
	}
	if vm.CreatedAt.IsZero() {
		vm.CreatedAt = time.Now().UTC()
	}
	if err := m.reserveIPLocked(vm, vm.CreatedAt); err != nil {
		return domain.VM{}, err
	}
	m.vms[vm.ID] = vm
	return vm, nil
}

// UpdateVM заменяет существующую VM (по ID). ErrNotFound, если VM нет.
// Пустой CreatedAt сохраняется из прежней версии.
//
// IP-пул: UpdateVM не пересматривает аллокации (предполагается смена статуса/
// метаданных, а не адреса); резервирование IP выполняют AllocateIP и CreateVM.
// Если нужно сменить IP — освободите старые аллокации (ReleaseIPsByService)
// и создайте VM заново либо выделите новый адрес через AllocateIP.
func (m *Memory) UpdateVM(vm domain.VM) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	prev, ok := m.vms[vm.ID]
	if !ok {
		return ErrNotFound
	}
	if vm.CreatedAt.IsZero() {
		vm.CreatedAt = prev.CreatedAt
	}
	m.vms[vm.ID] = vm
	return nil
}

// DeleteVM удаляет VM по ID (ErrNotFound, если нет). Освобождение IP-аллокаций
// выполняется отдельно через ReleaseIPsByService.
func (m *Memory) DeleteVM(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.vms[id]; !ok {
		return ErrNotFound
	}
	delete(m.vms, id)
	return nil
}

// ListDeploysByService возвращает деплои сервиса хронологически (CreatedAt, затем ID).
func (m *Memory) ListDeploysByService(serviceID string) ([]domain.Deploy, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]domain.Deploy, 0)
	for _, d := range m.deploys {
		if d.ServiceID == serviceID {
			out = append(out, d)
		}
	}
	slices.SortFunc(out, func(a, b domain.Deploy) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out, nil
}

// CreateDeploy добавляет деплой. Пустой ID генерируется, нулевой CreatedAt → now.
// Дубликат ID — ErrConflict.
func (m *Memory) CreateDeploy(d domain.Deploy) (domain.Deploy, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if d.ID == "" {
		d.ID = m.deployIDLocked()
	}
	if _, exists := m.deploys[d.ID]; exists {
		return domain.Deploy{}, ErrConflict
	}
	if d.CreatedAt.IsZero() {
		d.CreatedAt = time.Now().UTC()
	}
	m.deploys[d.ID] = d
	return d, nil
}

// --- Аудит ---

// AppendAudit добавляет запись аудита. Пустой ID генерируется, нулевой TS → now.
// Дубликат ID — ErrConflict.
func (m *Memory) AppendAudit(a domain.AuditLog) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if a.ID == "" {
		a.ID = m.auditIDLocked()
	}
	if slices.ContainsFunc(m.audit, func(x domain.AuditLog) bool { return x.ID == a.ID }) {
		return ErrConflict
	}
	if a.TS.IsZero() {
		a.TS = time.Now().UTC()
	}
	m.audit = append(m.audit, a)
	return nil
}

// ListAudit возвращает записи аудита хронологически (TS, затем ID).
// Пустой groupID — все записи (для администратора).
func (m *Memory) ListAudit(groupID string) ([]domain.AuditLog, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]domain.AuditLog, 0, len(m.audit))
	for _, a := range m.audit {
		if groupID != "" && a.GroupID != groupID {
			continue
		}
		out = append(out, a)
	}
	slices.SortFunc(out, func(a, b domain.AuditLog) int {
		if c := a.TS.Compare(b.TS); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out, nil
}

// --- Жизненный цикл ---

// Seed атомарно заменяет содержимое хранилища переданными данными.
// При ошибке валидации (пустые/дублирующиеся ID, дубли idempotency_key,
// конфликт IP у VMs) состояние хранилища не меняется.
//
// Дополнительно: для каждой VM, чей IP попадает в один из пулов, создаётся
// аллокация NetBox (чтобы AllocateIP не выдал занятый адрес повторно).
func (m *Memory) Seed(data domain.SeedData) error {
	st, err := newMemoryFromSeed(data)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	// Копируем поля по отдельности: sync.RWMutex копировать нельзя.
	m.users = st.users
	m.groups = st.groups
	m.memberships = st.memberships
	m.services = st.services
	m.quotas = st.quotas
	m.resources = st.resources
	m.operations = st.operations
	m.opKeys = st.opKeys
	m.pods = st.pods
	m.podLogs = st.podLogs
	m.pools = st.pools
	m.allocations = st.allocations
	m.allocKeys = st.allocKeys
	m.vms = st.vms
	m.deploys = st.deploys
	m.audit = st.audit
	m.seq = st.seq
	return nil
}

// Close реализует Store; для memory-хранилища делать нечего.
func (m *Memory) Close() error { return nil }

// newMemoryFromSeed собирает новое состояние из SeedData с валидацией.
func newMemoryFromSeed(data domain.SeedData) (*Memory, error) {
	st := newMemory()
	now := time.Now().UTC()

	for _, g := range data.Groups {
		if g.ID == "" {
			return nil, errors.New("seed: group with empty ID")
		}
		if _, dup := st.groups[g.ID]; dup {
			return nil, fmt.Errorf("%w: duplicate group %s", ErrConflict, g.ID)
		}
		if g.CreatedAt.IsZero() {
			g.CreatedAt = now
		}
		st.groups[g.ID] = g
	}
	for _, u := range data.Users {
		if u.ID == "" || u.Login == "" {
			return nil, fmt.Errorf("seed: user with empty ID or login: %+v", u)
		}
		if _, dup := st.users[u.ID]; dup {
			return nil, fmt.Errorf("%w: duplicate user %s", ErrConflict, u.ID)
		}
		for _, existing := range st.users {
			if existing.Login == u.Login {
				return nil, fmt.Errorf("%w: duplicate login %s", ErrConflict, u.Login)
			}
		}
		st.users[u.ID] = u
	}
	for _, ms := range data.Memberships {
		if ms.UserID == "" || ms.GroupID == "" {
			return nil, fmt.Errorf("seed: membership with empty user/group: %+v", ms)
		}
		for _, existing := range st.memberships {
			if existing.UserID == ms.UserID && existing.GroupID == ms.GroupID {
				return nil, fmt.Errorf("%w: duplicate membership %s/%s", ErrConflict, ms.UserID, ms.GroupID)
			}
		}
		st.memberships = append(st.memberships, ms)
	}
	for _, s := range data.Services {
		if s.ID == "" {
			return nil, errors.New("seed: service with empty ID")
		}
		if _, dup := st.services[s.ID]; dup {
			return nil, fmt.Errorf("%w: duplicate service %s", ErrConflict, s.ID)
		}
		st.services[s.ID] = cloneService(s)
	}
	for _, q := range data.Quotas {
		if q.GroupID == "" {
			return nil, errors.New("seed: quota with empty group ID")
		}
		key := quotaKey{groupID: q.GroupID, rt: q.ResourceType}
		if _, dup := st.quotas[key]; dup {
			return nil, fmt.Errorf("%w: duplicate quota %s/%s", ErrConflict, q.GroupID, q.ResourceType)
		}
		st.quotas[key] = q
	}
	for _, r := range data.Resources {
		if r.ID == "" {
			return nil, errors.New("seed: resource with empty ID")
		}
		if _, dup := st.resources[r.ID]; dup {
			return nil, fmt.Errorf("%w: duplicate resource %s", ErrConflict, r.ID)
		}
		st.resources[r.ID] = cloneResource(r)
	}
	for _, p := range data.Pods {
		if p.ID == "" {
			return nil, errors.New("seed: pod with empty ID")
		}
		if _, dup := st.pods[p.ID]; dup {
			return nil, fmt.Errorf("%w: duplicate pod %s", ErrConflict, p.ID)
		}
		st.pods[p.ID] = p
	}
	for _, l := range data.PodLogs {
		if l.ID == "" {
			return nil, errors.New("seed: pod log with empty ID")
		}
		if slices.ContainsFunc(st.podLogs, func(x domain.PodLog) bool { return x.ID == l.ID }) {
			return nil, fmt.Errorf("%w: duplicate pod log %s", ErrConflict, l.ID)
		}
		st.podLogs = append(st.podLogs, l)
	}
	for _, p := range data.NetBoxPools {
		if p.ID == "" {
			return nil, errors.New("seed: netbox pool with empty ID")
		}
		if _, dup := st.pools[p.ID]; dup {
			return nil, fmt.Errorf("%w: duplicate netbox pool %s", ErrConflict, p.ID)
		}
		st.pools[p.ID] = p
	}
	for _, op := range data.Operations {
		if op.ID == "" {
			return nil, errors.New("seed: operation with empty ID")
		}
		if _, dup := st.operations[op.ID]; dup {
			return nil, fmt.Errorf("%w: duplicate operation %s", ErrConflict, op.ID)
		}
		if op.IdempotencyKey != "" {
			if _, dup := st.opKeys[op.IdempotencyKey]; dup {
				return nil, fmt.Errorf("%w: duplicate idempotency key %s", ErrConflict, op.IdempotencyKey)
			}
			st.opKeys[op.IdempotencyKey] = op.ID
		}
		if op.Status == "" {
			op.Status = domain.OpPending
		}
		st.operations[op.ID] = cloneOperation(op)
	}
	for _, vm := range data.VMs {
		if vm.ID == "" {
			return nil, errors.New("seed: vm with empty ID")
		}
		if _, dup := st.vms[vm.ID]; dup {
			return nil, fmt.Errorf("%w: duplicate vm %s", ErrConflict, vm.ID)
		}
		if vm.CreatedAt.IsZero() {
			vm.CreatedAt = now
		}
		st.vms[vm.ID] = vm
	}
	for _, d := range data.Deploys {
		if d.ID == "" {
			return nil, errors.New("seed: deploy with empty ID")
		}
		if _, dup := st.deploys[d.ID]; dup {
			return nil, fmt.Errorf("%w: duplicate deploy %s", ErrConflict, d.ID)
		}
		if d.CreatedAt.IsZero() {
			d.CreatedAt = now
		}
		st.deploys[d.ID] = d
	}
	for _, a := range data.AuditLogs {
		if a.ID == "" {
			return nil, errors.New("seed: audit log with empty ID")
		}
		if slices.ContainsFunc(st.audit, func(x domain.AuditLog) bool { return x.ID == a.ID }) {
			return nil, fmt.Errorf("%w: duplicate audit log %s", ErrConflict, a.ID)
		}
		if a.TS.IsZero() {
			a.TS = now
		}
		st.audit = append(st.audit, a)
	}

	// Аллокации под seeded VMs: пул должен учитывать уже занятые адреса.
	if err := seedAllocationsFromVMs(st, data.VMs); err != nil {
		return nil, err
	}
	return st, nil
}

// seedAllocationsFromVMs регистрирует в пулах IP, занятые seeded-виртуалками
// (та же логика, что и в CreateVM). Если IP не попадает ни в один пул — VM
// считается внешней, аллокация не создаётся.
func seedAllocationsFromVMs(st *Memory, vms []domain.VM) error {
	if len(st.pools) == 0 {
		return nil
	}
	for _, vm := range vms {
		// Берём нормализованную копию из состояния (CreatedAt уже заполнен).
		stored := vm
		if v, ok := st.vms[vm.ID]; ok {
			stored = v
		}
		if err := st.reserveIPLocked(stored, stored.CreatedAt); err != nil {
			return fmt.Errorf("seed: vm %s: %w", vm.ID, err)
		}
	}
	return nil
}

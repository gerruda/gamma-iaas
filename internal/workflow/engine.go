// Package workflow реализует движок долгих операций провижининга Gamma-IaaS:
// конечный автомат операции (pending → provisioning → active / error), набор
// идемпотентных шагов, идемпотентный Submit по IdempotencyKey, откат частично
// созданных артефактов (компенсацию), Retry после ошибки и реконсиляцию
// зависших операций (PLAN.md §7).
//
// Параметры запроса хранятся в Operation.Params["request"] как JSON-строка,
// поэтому шаги могут возобновляться после рестарта/повтора, а операция
// переживёт переезд на PostgreSQL.
package workflow

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"gamma-iaas/internal/domain"
	"gamma-iaas/internal/store"
)

const (
	// TypeCreateService — операция «создать сервис и его ресурсы».
	TypeCreateService = "create_service"
	// TypeAddResource — операция «добавить ресурсы существующему сервису».
	TypeAddResource = "add_resource"

	// DefaultPlaybook — playbook, передаваемый AnsibleRunner.Run.
	DefaultPlaybook = "ansible/bootstrap.yml"

	// ActionMarkedError — Action в ReconcileResult: операция помечена error
	// как зависшая в provisioning.
	ActionMarkedError = "marked_error"

	// vmProvider — провайдер мок-адаптера ВМ.
	vmProvider = "vx-mock"

	defaultStuckAfter = 5 * time.Minute
	defaultRunTimeout = 30 * time.Second
)

// ResourceSpec — описание заказываемого ресурса в запросе провижининга.
type ResourceSpec struct {
	Type   domain.ResourceType `json:"type"`
	Name   string              `json:"name"`
	Params map[string]any      `json:"params,omitempty"`
}

// Request — параметры запуска операции провижининга.
//
// Type:
//   - TypeCreateService — Service != nil (сервис создаётся операцией);
//   - TypeAddResource — ServiceID задан (ресурсы добавляются существующему сервису).
type Request struct {
	IdempotencyKey string          `json:"idempotency_key,omitempty"`
	GroupID        string          `json:"group_id"`
	UserID         string          `json:"user_id,omitempty"`
	Type           string          `json:"type"`
	Service        *domain.Service `json:"service,omitempty"`
	ServiceID      string          `json:"service_id,omitempty"`
	Resources      []ResourceSpec  `json:"resources,omitempty"`
}

// ReconcileResult — итог реконсиляции одной операции.
type ReconcileResult struct {
	OperationID string `json:"operation_id"`
	Action      string `json:"action"`
	Message     string `json:"message"`
}

// Runner — публичный интерфейс движка для server/agent/gRPC.
type Runner interface {
	Submit(ctx context.Context, req Request) (domain.Operation, error)
	Retry(ctx context.Context, opID string) (domain.Operation, error)
	Reconcile(ctx context.Context) ([]ReconcileResult, error)
}

// AnsibleRunner — запуск ansible-playbook (реальный процесс или фейк в тестах).
type AnsibleRunner interface {
	Run(ctx context.Context, playbook string, vars map[string]string) (string, error)
}

// Options — настройки движка. Store обязателен; остальные поля имеют дефолты:
// Now → time.Now, StuckAfter → 5m, RunTimeout → 30s.
type Options struct {
	Store      store.Store
	Ansible    AnsibleRunner
	Now        func() time.Time
	StuckAfter time.Duration
	RunTimeout time.Duration
}

// Engine — реализация Runner.
//
// Публичные методы потокобезопасны. Выполнение операций (Run/Retry/Reconcile)
// сериализуется внутренним мьютексом: конкурентные Submit с одним ключом
// возвращают одну операцию, а её шаги выполняются ровно один раз.
type Engine struct {
	store      store.Store
	ansible    AnsibleRunner
	now        func() time.Time
	stuckAfter time.Duration
	runTimeout time.Duration

	mu sync.Mutex // сериализует Run/Retry/Reconcile
}

var _ Runner = (*Engine)(nil)

// New создаёт движок, подставляя дефолты для незаполненных полей Options.
func New(opts Options) *Engine {
	e := &Engine{
		store:      opts.Store,
		ansible:    opts.Ansible,
		now:        opts.Now,
		stuckAfter: opts.StuckAfter,
		runTimeout: opts.RunTimeout,
	}
	if e.now == nil {
		e.now = time.Now
	}
	if e.stuckAfter <= 0 {
		e.stuckAfter = defaultStuckAfter
	}
	if e.runTimeout <= 0 {
		e.runTimeout = defaultRunTimeout
	}
	return e
}

// stepNamesFor возвращает имена шагов операции в порядке выполнения.
func stepNamesFor(opType string) ([]string, bool) {
	switch opType {
	case TypeCreateService:
		return []string{
			"create_service",
			"check_quota",
			"netbox_allocate_ip",
			"create_vm",
			"ansible_bootstrap",
			"gitlab_deploy",
			"provision_resources",
			"finalize",
		}, true
	case TypeAddResource:
		return []string{"check_quota", "provision_resources", "finalize"}, true
	default:
		return nil, false
	}
}

// Create создаёт (или возвращает существующую по IdempotencyKey) операцию
// в статусе pending, не запуская её. Пустой IdempotencyKey генерируется.
//
// Семантика идемпотентности: тот же IdempotencyKey → та же операция (тело
// запроса не сверяется); гонка CreateOperation (ErrConflict) разрешается
// повторным чтением по ключу.
func (e *Engine) Create(ctx context.Context, req Request) (domain.Operation, error) {
	if e.store == nil {
		return domain.Operation{}, errors.New("workflow: store не настроен")
	}
	if err := ctx.Err(); err != nil {
		return domain.Operation{}, err
	}
	if _, ok := stepNamesFor(req.Type); !ok {
		return domain.Operation{}, fmt.Errorf("workflow: неизвестный тип операции %q", req.Type)
	}
	if req.IdempotencyKey != "" {
		existing, err := e.store.GetOperationByIdempotencyKey(req.IdempotencyKey)
		if err == nil {
			return existing, nil
		}
		if !errors.Is(err, store.ErrNotFound) {
			return domain.Operation{}, fmt.Errorf("workflow: поиск операции по ключу %q: %w", req.IdempotencyKey, err)
		}
	}

	req, err := e.normalizeRequest(req)
	if err != nil {
		return domain.Operation{}, err
	}
	steps, _ := stepNamesFor(req.Type)
	payload, err := json.Marshal(req)
	if err != nil {
		return domain.Operation{}, fmt.Errorf("workflow: сериализация запроса: %w", err)
	}

	now := e.now()
	op := domain.Operation{
		IdempotencyKey: req.IdempotencyKey,
		GroupID:        req.GroupID,
		ServiceID:      req.ServiceID,
		Type:           req.Type,
		Status:         domain.OpPending,
		Steps:          make([]domain.OperationStep, len(steps)),
		Params:         map[string]any{"request": string(payload)},
		Result:         map[string]any{},
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	for i, name := range steps {
		op.Steps[i] = domain.OperationStep{Name: name, Status: domain.StepPending}
	}
	created, err := e.store.CreateOperation(op)
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			// Гонка: операцию с тем же ключом уже создал другой вызывающий.
			if existing, gerr := e.store.GetOperationByIdempotencyKey(req.IdempotencyKey); gerr == nil {
				return existing, nil
			}
		}
		return domain.Operation{}, fmt.Errorf("workflow: создание операции: %w", err)
	}
	return created, nil
}

// Submit = Create + асинхронный запуск Run в горутине с независимым контекстом
// (таймаут RunTimeout). Возвращает снимок операции на момент создания.
//
// Для уже активной/удалённой операции запуск не производится; pending и
// provisioning (в т.ч. возвращённые по идемпотентному ключу после сбоя
// процесса) возобновляются — шаги идемпотентны.
func (e *Engine) Submit(ctx context.Context, req Request) (domain.Operation, error) {
	op, err := e.Create(ctx, req)
	if err != nil {
		return domain.Operation{}, err
	}
	switch op.Status {
	case domain.OpPending, domain.OpProvisioning:
		go func(id string) {
			runCtx, cancel := context.WithTimeout(context.Background(), e.runTimeout)
			defer cancel()
			_ = e.Run(runCtx, id)
		}(op.ID)
	}
	return op, nil
}

// Run синхронно выполняет операцию: pending → provisioning → active.
//
// Уже выполненные (done) шаги пропускаются, поэтому Run можно безопасно
// вызывать повторно для возобновления операции (все шаги идемпотентны).
//
// Поведение по статусам:
//   - active / deleted / deleting — no-op, nil;
//   - error — ошибка (перезапуск только через Retry);
//   - ошибка шага: шаг StepError, операция error + Error, компенсация,
//     возвращается ошибка (обёртка причины);
//   - нет/битый Params["request"] (например, seeded-операция) — ошибка без
//     изменения состояния операции.
func (e *Engine) Run(ctx context.Context, opID string) error {
	if e.store == nil {
		return errors.New("workflow: store не настроен")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.runLocked(ctx, opID)
}

// runLocked — тело Run; вызывается под e.mu.
func (e *Engine) runLocked(ctx context.Context, opID string) error {
	op, err := e.store.GetOperation(opID)
	if err != nil {
		return fmt.Errorf("workflow: загрузка операции %s: %w", opID, err)
	}
	switch op.Status {
	case domain.OpActive, domain.OpDeleted, domain.OpDeleting:
		return nil
	case domain.OpError:
		return fmt.Errorf("workflow: операция %s в статусе error (для перезапуска используйте Retry): %s", op.ID, op.Error)
	}
	req, err := decodeRequest(op)
	if err != nil {
		return fmt.Errorf("workflow: операция %s: %w", op.ID, err)
	}
	if op.Result == nil {
		op.Result = map[string]any{}
	}
	op.Status = domain.OpProvisioning
	op.Error = ""
	if err := e.save(&op); err != nil {
		return err
	}

	for i := range op.Steps {
		if op.Steps[i].Status == domain.StepDone {
			continue // уже выполненный шаг не переделываем
		}
		if cerr := ctx.Err(); cerr != nil {
			return e.failLocked(&op, &req, i, fmt.Errorf("выполнение прервано: %w", cerr))
		}
		op.Steps[i].Status = domain.StepRunning
		op.Steps[i].Message = ""
		op.Steps[i].StartedAt = e.now()
		op.Steps[i].FinishedAt = time.Time{}
		if err := e.save(&op); err != nil {
			return err
		}
		msg, err := e.execStep(ctx, &op, &req, op.Steps[i].Name)
		if err != nil {
			return e.failLocked(&op, &req, i, err)
		}
		op.Steps[i].Status = domain.StepDone
		op.Steps[i].Message = msg
		op.Steps[i].FinishedAt = e.now()
		if err := e.save(&op); err != nil {
			return err
		}
	}
	op.Status = domain.OpActive
	op.Error = ""
	return e.save(&op)
}

// failLocked фиксирует ошибку шага, выполняет компенсацию и сохраняет операцию.
// Возвращает ошибку с причиной (для Run/Retry).
func (e *Engine) failLocked(op *domain.Operation, req *Request, stepIdx int, cause error) error {
	now := e.now()
	step := &op.Steps[stepIdx]
	step.Status = domain.StepError
	step.Message = cause.Error()
	if step.StartedAt.IsZero() {
		step.StartedAt = now
	}
	step.FinishedAt = now
	op.Status = domain.OpError
	op.Error = fmt.Sprintf("шаг %s: %v", step.Name, cause)
	// Сначала фиксируем ошибку, затем откатываем созданное.
	if err := e.save(op); err != nil {
		return err
	}
	if compErr := e.compensateLocked(op, req); compErr != nil {
		op.Error += "; компенсация: " + compErr.Error()
	}
	if err := e.save(op); err != nil {
		return err
	}
	return fmt.Errorf("workflow: операция %s: %w", op.ID, cause)
}

// save сохраняет операцию и обновляет UpdatedAt.
func (e *Engine) save(op *domain.Operation) error {
	op.UpdatedAt = e.now()
	if err := e.store.UpdateOperation(*op); err != nil {
		return fmt.Errorf("workflow: сохранение операции %s: %w", op.ID, err)
	}
	return nil
}

// Retry перезапускает операцию в статусе error.
//
// Поведение:
//   - не error (active/pending/provisioning/...) — операция возвращается как есть, nil;
//   - error: сбрасываются Error и все не-done шаги (error/running/pending → pending),
//     статус → provisioning, затем выполняется Run (done-шаги не переделываются);
//   - нет/битый Params["request"] (например, seeded-операция) — понятная ошибка,
//     состояние операции не меняется;
//   - если перезапуск снова упал на шаге, возвращается актуальный снимок операции
//     (Status=error, Error заполнен) и nil: состояние отражено в самой операции.
//     Ошибка возвращается только для операционных сбоев (загрузка/сохранение и т.п.).
func (e *Engine) Retry(ctx context.Context, opID string) (domain.Operation, error) {
	if e.store == nil {
		return domain.Operation{}, errors.New("workflow: store не настроен")
	}
	if err := ctx.Err(); err != nil {
		return domain.Operation{}, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()

	op, err := e.store.GetOperation(opID)
	if err != nil {
		return domain.Operation{}, fmt.Errorf("workflow: загрузка операции %s: %w", opID, err)
	}
	if op.Status != domain.OpError {
		return op, nil
	}
	if _, err := decodeRequest(op); err != nil {
		return op, fmt.Errorf("workflow: операция %s: %w", op.ID, err)
	}
	op.Status = domain.OpProvisioning
	op.Error = ""
	for i := range op.Steps {
		if op.Steps[i].Status == domain.StepDone {
			continue
		}
		op.Steps[i].Status = domain.StepPending
		op.Steps[i].Message = ""
		op.Steps[i].StartedAt = time.Time{}
		op.Steps[i].FinishedAt = time.Time{}
	}
	if err := e.save(&op); err != nil {
		return op, err
	}
	runErr := e.runLocked(ctx, op.ID)
	latest, gerr := e.store.GetOperation(op.ID)
	if gerr != nil {
		return op, fmt.Errorf("workflow: загрузка операции %s: %w", op.ID, gerr)
	}
	if runErr != nil && latest.Status != domain.OpError {
		// Операционная ошибка, не зафиксированная как ошибка шага.
		return latest, runErr
	}
	return latest, nil
}

// Reconcile помечает error операции, зависшие в provisioning дольше StuckAfter.
//
// Критерий «зависла»: статус provisioning и now - UpdatedAt >= StuckAfter
// (для операций без UpdatedAt — от CreatedAt). У зависшей операции:
//   - статус → error, Error — описание зависания;
//   - шаг в статусе running → error (с сообщением и FinishedAt);
//   - остальные шаги не меняются (done остаются done, pending — pending);
//   - пишется аудит с action "operation.marked_error";
//   - в результат попадает ReconcileResult{OperationID, Action: "marked_error", Message}.
//
// Компенсация при реконсиляции НЕ выполняется: артефакты done-шагов остаются,
// поэтому операцию можно продолжить через Retry (шаги идемпотентны) без дублей.
// Повторный Reconcile идемпотентен: уже помеченные error операции не трогаются.
// Возвращаются только реально изменённые операции (для пустого результата —
// пустой не-nil слайс).
func (e *Engine) Reconcile(ctx context.Context) ([]ReconcileResult, error) {
	if e.store == nil {
		return nil, errors.New("workflow: store не настроен")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()

	ops, err := e.store.ListOperationsByStatus(domain.OpProvisioning)
	if err != nil {
		return nil, fmt.Errorf("workflow: список операций: %w", err)
	}
	now := e.now()
	out := make([]ReconcileResult, 0)
	for _, op := range ops {
		ref := op.UpdatedAt
		if ref.IsZero() {
			ref = op.CreatedAt
		}
		if now.Sub(ref) < e.stuckAfter {
			continue
		}
		message := fmt.Sprintf("операция зависла в provisioning дольше %s (обнаружено reconcile)", e.stuckAfter)
		for i := range op.Steps {
			if op.Steps[i].Status != domain.StepRunning {
				continue
			}
			op.Steps[i].Status = domain.StepError
			if op.Steps[i].Message == "" {
				op.Steps[i].Message = message
			}
			if op.Steps[i].FinishedAt.IsZero() {
				op.Steps[i].FinishedAt = now
			}
		}
		op.Status = domain.OpError
		op.Error = message
		if err := e.save(&op); err != nil {
			return out, err
		}
		userID := "system"
		if req, derr := decodeRequest(op); derr == nil && req.UserID != "" {
			userID = req.UserID
		}
		e.audit(userID, op.GroupID, "operation.marked_error", op.ID, message)
		out = append(out, ReconcileResult{OperationID: op.ID, Action: ActionMarkedError, Message: message})
	}
	return out, nil
}

// audit пишет запись аудита; ошибки аудита не должны ронять провижининг.
func (e *Engine) audit(userID, groupID, action, target, detail string) {
	if userID == "" {
		userID = "system"
	}
	_ = e.store.AppendAudit(domain.AuditLog{
		TS:      e.now(),
		UserID:  userID,
		GroupID: groupID,
		Action:  action,
		Target:  target,
		Detail:  detail,
	})
}

// normalizeRequest проверяет и дополняет запрос перед сохранением в операцию:
// копирует Service (не мутируя структуру вызывающего), назначает ID сервиса и
// ключ идемпотентности, выводит GroupID, подставляет имена ресурсов по умолчанию.
func (e *Engine) normalizeRequest(req Request) (Request, error) {
	slug := ""
	switch req.Type {
	case TypeCreateService:
		if req.Service == nil {
			return Request{}, errors.New("workflow: для create_service требуется Service")
		}
		svc := *req.Service // копия: вызывающий не должен меняться
		if req.GroupID == "" {
			req.GroupID = svc.GroupID
		}
		if svc.GroupID == "" {
			svc.GroupID = req.GroupID
		}
		if req.GroupID == "" {
			return Request{}, errors.New("workflow: group_id обязателен")
		}
		if svc.Slug == "" {
			svc.Slug = slugify(svc.Name)
			if svc.Slug == "" {
				svc.Slug = "service"
			}
		}
		if svc.Name == "" {
			svc.Name = svc.Slug
		}
		if svc.Status == "" {
			svc.Status = domain.ServicePending
		}
		if svc.ID == "" {
			id, err := e.generateServiceID()
			if err != nil {
				return Request{}, err
			}
			svc.ID = id
		}
		req.Service = &svc
		req.ServiceID = svc.ID
		slug = svc.Slug
	case TypeAddResource:
		if req.ServiceID == "" {
			return Request{}, errors.New("workflow: для add_resource требуется service_id")
		}
		svc, err := e.store.GetService(req.ServiceID)
		if err != nil {
			return Request{}, fmt.Errorf("workflow: сервис %s: %w", req.ServiceID, err)
		}
		if req.GroupID == "" {
			req.GroupID = svc.GroupID
		}
		slug = svc.Slug
	default:
		return Request{}, fmt.Errorf("workflow: неизвестный тип операции %q", req.Type)
	}
	if _, err := e.store.GetGroup(req.GroupID); err != nil {
		return Request{}, fmt.Errorf("workflow: группа %s: %w", req.GroupID, err)
	}
	if req.Type == TypeAddResource && len(req.Resources) == 0 {
		return Request{}, errors.New("workflow: add_resource требует хотя бы один ресурс")
	}
	resources := make([]ResourceSpec, len(req.Resources))
	for i, spec := range req.Resources {
		if spec.Type == "" {
			return Request{}, fmt.Errorf("workflow: ресурс #%d: пустой тип", i+1)
		}
		if !isKnownResourceType(spec.Type) {
			return Request{}, fmt.Errorf("workflow: ресурс #%d: неизвестный тип %q", i+1, spec.Type)
		}
		if spec.Name == "" {
			spec.Name = defaultResourceName(slug, spec.Type)
		}
		resources[i] = spec
	}
	req.Resources = resources
	if req.IdempotencyKey == "" {
		key, err := randomHex(8)
		if err != nil {
			return Request{}, fmt.Errorf("workflow: генерация idempotency_key: %w", err)
		}
		req.IdempotencyKey = "wf-" + key
	}
	return req, nil
}

// isKnownResourceType — allowlist типов ресурсов, допустимых в запросе
// workflow: 4 управляемых ресурса + cpu/ram (используются для расчёта VM).
// Недоверенный вывод LLM не должен протаскивать произвольные типы.
func isKnownResourceType(rt domain.ResourceType) bool {
	switch rt {
	case domain.ResourceCPU, domain.ResourceRAM,
		domain.ResourcePostgres, domain.ResourceKafka,
		domain.ResourceRedis, domain.ResourceMemcached:
		return true
	default:
		return false
	}
}

// generateServiceID генерирует свободный ID сервиса вида "svc-<12 hex>".
func (e *Engine) generateServiceID() (string, error) {
	for attempt := 0; attempt < 5; attempt++ {
		h, err := randomHex(6)
		if err != nil {
			return "", fmt.Errorf("workflow: генерация ID сервиса: %w", err)
		}
		id := "svc-" + h
		if _, err := e.store.GetService(id); errors.Is(err, store.ErrNotFound) {
			return id, nil
		} else if err != nil {
			return "", fmt.Errorf("workflow: проверка ID сервиса %s: %w", id, err)
		}
	}
	return "", errors.New("workflow: не удалось сгенерировать уникальный ID сервиса")
}

// randomHex возвращает n случайных байт в hex (2n символов).
func randomHex(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// slugify приводит имя к slug: нижний регистр, [a-z0-9] и '-'.
func slugify(name string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			lastDash = false
		case r == '-' || r == '_' || r == ' ' || r == '.' || r == '/':
			if !lastDash && b.Len() > 0 {
				b.WriteByte('-')
				lastDash = true
			}
		default:
			if !lastDash && b.Len() > 0 {
				b.WriteByte('-')
				lastDash = true
			}
		}
	}
	return strings.Trim(b.String(), "-")
}

// defaultResourceName — имя ресурса по умолчанию: <slug>-db/-topic/-cache/-memcached/-cpu/-ram.
func defaultResourceName(slug string, rt domain.ResourceType) string {
	if slug == "" {
		slug = "service"
	}
	suffix := string(rt)
	switch rt {
	case domain.ResourcePostgres:
		suffix = "db"
	case domain.ResourceKafka:
		suffix = "topic"
	case domain.ResourceRedis:
		suffix = "cache"
	case domain.ResourceMemcached:
		suffix = "memcached"
	case domain.ResourceCPU:
		suffix = "cpu"
	case domain.ResourceRAM:
		suffix = "ram"
	}
	return slug + "-" + suffix
}

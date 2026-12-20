// Package agent реализует ИИ-ассистента портала Gamma-IaaS: разбирает сообщение
// пользователя в llm.Intent, проверяет доступ к группе, собирает запрос
// провижининга и запускает его через workflow.Runner, дожидаясь терминального
// статуса и формируя отчёт (PLAN.md §8).
package agent

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"gamma-iaas/internal/auth"
	"gamma-iaas/internal/domain"
	"gamma-iaas/internal/llm"
	"gamma-iaas/internal/store"
	"gamma-iaas/internal/workflow"
)

// ErrForbidden — пользователь не имеет доступа к группе (не admin и не участник).
var ErrForbidden = errors.New("agent: forbidden")

const (
	// maxMessageRunes — максимум символов в сообщении пользователя (защита от
	// раздувания промпта/злоупотребления).
	maxMessageRunes = 4000
	// maxServiceNameRunes — максимум символов в имени сервиса из Intent.
	maxServiceNameRunes = 64
	// maxResourceNameRunes — максимум символов в имени ресурса из Intent.
	maxResourceNameRunes = 64
	// maxResourcesPerRequest — максимум ресурсов в одном запросе.
	maxResourcesPerRequest = 10
)

// sanitizeDisplayName нормализует имя из ответа LLM: убирает управляющие
// символы (C0, DEL, C1), схлопывает пробелы и ограничивает длину.
func sanitizeDisplayName(s string, maxRunes int) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if maxRunes > 0 && utf8.RuneCountInString(s) > maxRunes {
		s = string([]rune(s)[:maxRunes])
	}
	return strings.TrimSpace(s)
}

// sanitizeServiceName — имя сервиса из Intent (очистка + лимит).
func sanitizeServiceName(s string) string {
	return sanitizeDisplayName(s, maxServiceNameRunes)
}

const (
	defaultWaitTimeout = 10 * time.Second
	defaultAgentName   = "new-service"
	waitPollInterval   = 25 * time.Millisecond

	// infoHint — подсказка, если LLM не вернул Reply для info/неизвестного действия.
	infoHint = "Я — ИИ-помощник Gamma-IaaS. Умею создавать сервисы и добавлять ресурсы. " +
		"Например: «нужен новый сервис payments с постгресом» или «добавь billing-api memcached»."

	// infoUnsafeHint — безопасный ответ вместо info/unknown-реплики LLM, которая
	// содержит инфраструктурные утверждения (IPv4/URL/маркеры отчёта) или
	// маркеры системного промпта: подтвердить такое без завершённой операции
	// нельзя, поэтому текст заменяется дисклеймером + стандартной подсказкой.
	infoUnsafeHint = "Я не могу подтвердить адреса, ручки или результат без завершённой операции. " + infoHint
)

var (
	// infoIPv4Re — IPv4-адрес в info-реплике LLM (выдуманный/преждевременный адрес).
	infoIPv4Re = regexp.MustCompile(`\b\d{1,3}(\.\d{1,3}){3}\b`)
	// infoReplyMarkers — подстроки (в нижнем регистре; сравнение
	// регистронезависимое), при которых info/unknown-ответ LLM нельзя
	// показывать пользователю как есть. Список не режет обычные подсказки:
	// «создать сервис», «добавить ресурс», «подготовлю операцию» проходят, а
	// утверждения «Создаю сервис», «завершена», «операция op-…» — нет.
	infoReplyMarkers = []string{
		// URL-схемы (включая любые нестандартные через «://»).
		"http://", "https://", "grpc://", "://",
		// Маркеры отчёта/результата провижининга.
		"адрес:", "ручки:", "ссылки:", "виртуалка поднялась", "создаю сервис",
		"добавляю ресурсы", "завершена", "завершилась ошибкой", "операция op-",
		"поднялась", "выделен",
		// Маркеры системного промпта (попытка утечки/инъекции).
		"безопасность (обязательно)", "user_message_", "group_context_", "<<<", ">>>",
	}
)

// Options — настройки агента. Store, Engine и LLM обязательны;
// Now → time.Now, WaitTimeout → 10s.
type Options struct {
	Store       store.Store
	Engine      workflow.Runner
	LLM         llm.Client
	Fallback    llm.Client
	Now         func() time.Time
	WaitTimeout time.Duration
}

// Result — результат обработки сообщения пользователя.
type Result struct {
	Reply     string            `json:"reply"`
	Intent    llm.Intent        `json:"intent"`
	Operation *domain.Operation `json:"operation,omitempty"`
}

// Agent — ИИ-помощник портала.
type Agent struct {
	store       store.Store
	engine      workflow.Runner
	llm         llm.Client
	fallback    llm.Client
	now         func() time.Time
	waitTimeout time.Duration
}

// New создаёт агента, подставляя дефолты Now (time.Now) и WaitTimeout (10s).
func New(opts Options) *Agent {
	a := &Agent{
		store:       opts.Store,
		engine:      opts.Engine,
		llm:         opts.LLM,
		fallback:    opts.Fallback,
		now:         opts.Now,
		waitTimeout: opts.WaitTimeout,
	}
	if a.now == nil {
		a.now = time.Now
	}
	if a.waitTimeout <= 0 {
		a.waitTimeout = defaultWaitTimeout
	}
	return a
}

// Handle обрабатывает сообщение пользователя в группе groupID.
//
// Алгоритм:
//   - доступ: admin или участник группы, иначе ErrForbidden;
//   - groupContext для LLM: сервисы группы строками «Name (slug)» + квоты (used/limit);
//   - Intent = LLM.ParseIntent; при ошибке — Fallback (если задан), иначе ошибка;
//   - create_service: собирает domain.Service (имя, уникальный slug, EtcdPrefix,
//     дефолтная схема настроек, docs/grafana-заглушки) и ресурсы с именами по
//     умолчанию <slug>-db/-topic/-cache/-memcached; Engine.Submit(Type create_service);
//   - add_resource: находит сервис группы по имени/slug из intent.ServiceName;
//     не найден → Result{Reply: «Не нашёл сервис …»} без операции; иначе
//     Engine.Submit(Type add_resource, ServiceID, Resources);
//   - info/неизвестное действие → подсказка без операции; текст LLM проходит
//     только если не содержит IPv4/URL, маркеров отчёта/провижининга и
//     маркеров системного промпта, иначе заменяется на infoUnsafeHint
//     (пустой Reply → infoHint);
//   - после Submit ждёт терминальный статус (poll GetOperation каждые 25ms,
//     до WaitTimeout, уважая ctx): active → Reply дополняется отчётом из
//     op.Result (message + address + endpoints + links); error → Reply с ошибкой;
//     не дождались (таймаут или отмена ctx) → «операция выполняется, id …»
//     с последним снимком операции и без ошибки.
func (a *Agent) Handle(ctx context.Context, user domain.User, ms []domain.Membership, groupID, message string) (Result, error) {
	if a.store == nil {
		return Result{}, errors.New("agent: store не настроен")
	}
	if a.engine == nil {
		return Result{}, errors.New("agent: workflow-движок не настроен")
	}
	if a.llm == nil {
		return Result{}, errors.New("agent: LLM-клиент не настроен")
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if !user.IsAdmin && !auth.IsMember(ms, groupID) {
		return Result{}, fmt.Errorf("%w: пользователь %s не состоит в группе %s", ErrForbidden, user.Login, groupID)
	}
	if utf8.RuneCountInString(message) > maxMessageRunes {
		return Result{}, fmt.Errorf("agent: сообщение слишком длинное (максимум %d символов)", maxMessageRunes)
	}
	group, err := a.store.GetGroup(groupID)
	if err != nil {
		return Result{}, fmt.Errorf("agent: группа %s: %w", groupID, err)
	}
	groupContext, err := a.buildGroupContext(group, groupID)
	if err != nil {
		return Result{}, err
	}
	intent, err := a.parseIntent(ctx, groupContext, message)
	if err != nil {
		return Result{}, fmt.Errorf("agent: разбор запроса: %w", err)
	}
	switch intent.Action {
	case "create_service":
		return a.handleCreateService(ctx, user, group, intent)
	case "add_resource":
		return a.handleAddResource(ctx, user, group, intent)
	default:
		// info и неизвестное действие: операции нет; LLM-текст проходит только
		// если не содержит инфраструктурных утверждений (IPv4/URL/маркеры
		// отчёта) и маркеров системного промпта, иначе — infoUnsafeHint.
		return Result{Reply: safeInfoReply(intent.Reply), Intent: intent}, nil
	}
}

// safeInfoReply возвращает безопасный текст для info/неизвестного действия:
//   - пустой/пробельный Reply → infoHint;
//   - Reply с IPv4/URL, маркерами отчёта/провижининга или маркерами системного
//     промпта → infoUnsafeHint (агент не подтверждает то, что не завершено);
//   - обычный benign-текст LLM → как есть (обрезанный по краям).
func safeInfoReply(reply string) string {
	reply = strings.TrimSpace(reply)
	if reply == "" {
		return infoHint
	}
	if isUnsafeInfoReply(reply) {
		return infoUnsafeHint
	}
	return reply
}

// isUnsafeInfoReply сообщает, содержит ли info-реплика LLM инфраструктурные
// утверждения (IPv4, URL, маркеры отчёта/результата) или маркеры системного
// промпта (попытка утечки/инъекции). Сравнение маркеров регистронезависимое.
func isUnsafeInfoReply(reply string) bool {
	if infoIPv4Re.MatchString(reply) {
		return true
	}
	lower := strings.ToLower(reply)
	for _, marker := range infoReplyMarkers {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// parseIntent вызывает основной LLM; при ошибке — Fallback (если задан).
func (a *Agent) parseIntent(ctx context.Context, groupContext, message string) (llm.Intent, error) {
	intent, err := a.llm.ParseIntent(ctx, groupContext, message)
	if err == nil {
		return intent, nil
	}
	if a.fallback == nil {
		return llm.Intent{}, err
	}
	if ferr := ctx.Err(); ferr != nil {
		return llm.Intent{}, ferr
	}
	intent, ferr := a.fallback.ParseIntent(ctx, groupContext, message)
	if ferr != nil {
		return llm.Intent{}, fmt.Errorf("primary: %w; fallback: %w", err, ferr)
	}
	return intent, nil
}

// buildGroupContext формирует контекст группы для LLM: сервисы «Name (slug)»
// и квоты с текущим использованием (used/limit).
func (a *Agent) buildGroupContext(group domain.Group, groupID string) (string, error) {
	services, err := a.store.ListServicesByGroup(groupID)
	if err != nil {
		return "", fmt.Errorf("agent: сервисы группы: %w", err)
	}
	quotas, err := a.store.ListQuotas(groupID)
	if err != nil {
		return "", fmt.Errorf("agent: квоты группы: %w", err)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Группа: %s, slug: %s\n", group.Name, group.Slug)
	b.WriteString("Сервисы группы:\n")
	if len(services) == 0 {
		b.WriteString("- (сервисов нет)\n")
	}
	for _, svc := range services {
		fmt.Fprintf(&b, "- %s (%s)\n", svc.Name, svc.Slug)
	}
	b.WriteString("Квоты группы:\n")
	if len(quotas) == 0 {
		b.WriteString("- (квоты не заданы)\n")
	}
	for _, q := range quotas {
		used, cerr := a.store.CountResourcesByGroup(groupID, q.ResourceType)
		if cerr != nil {
			used = 0
		}
		fmt.Fprintf(&b, "- %s: %d/%d\n", q.ResourceType, used, q.Limit)
	}
	return b.String(), nil
}

// handleCreateService собирает новый сервис и запускает create_service.
func (a *Agent) handleCreateService(ctx context.Context, user domain.User, group domain.Group, intent llm.Intent) (Result, error) {
	name := sanitizeServiceName(intent.ServiceName)
	if name == "" {
		name = defaultAgentName
	}
	allServices, err := a.store.ListServices()
	if err != nil {
		return Result{Intent: intent}, fmt.Errorf("agent: список сервисов: %w", err)
	}
	taken := make(map[string]bool, len(allServices))
	for _, svc := range allServices {
		taken[svc.Slug] = true
	}
	slug := uniqueSlug(slugify(name), taken)
	svc := domain.Service{
		GroupID:        group.ID,
		Name:           name,
		Slug:           slug,
		Description:    fmt.Sprintf("Сервис %s, созданный ИИ-помощником", name),
		RepoURL:        "https://gitlab.gamma.local/demo/" + slug + ".git",
		DocsURL:        "https://docs.gamma.local/iaas/services/" + slug,
		GrafanaURL:     "https://grafana.gamma.local/d/" + slug,
		EtcdPrefix:     "/gamma/services/" + slug + "/config/",
		Status:         domain.ServicePending,
		SettingsSchema: defaultSettingsSchema(),
		CreatedAt:      a.now(),
	}
	resources := buildResources(slug, intent.Resources)
	op, err := a.engine.Submit(ctx, workflow.Request{
		GroupID:   group.ID,
		UserID:    user.ID,
		Type:      workflow.TypeCreateService,
		Service:   &svc,
		Resources: resources,
	})
	if err != nil {
		return Result{Intent: intent}, fmt.Errorf("agent: запуск операции: %w", err)
	}
	base := fmt.Sprintf("Создаю сервис «%s» (slug %s)", name, slug)
	return a.waitAndReport(ctx, base, intent, op), nil
}

// handleAddResource находит сервис группы и запускает add_resource.
func (a *Agent) handleAddResource(ctx context.Context, user domain.User, group domain.Group, intent llm.Intent) (Result, error) {
	services, err := a.store.ListServicesByGroup(group.ID)
	if err != nil {
		return Result{Intent: intent}, fmt.Errorf("agent: сервисы группы: %w", err)
	}
	svc, ok := findServiceByName(services, intent.ServiceName)
	if !ok {
		return Result{Reply: notFoundReply(group, services, intent.ServiceName), Intent: intent}, nil
	}
	resources := buildResources(svc.Slug, intent.Resources)
	if len(resources) == 0 {
		return Result{
			Reply:  "Уточните, какой ресурс добавить: postgres_db, kafka_topic, redis или memcached.",
			Intent: intent,
		}, nil
	}
	op, err := a.engine.Submit(ctx, workflow.Request{
		GroupID:   group.ID,
		UserID:    user.ID,
		Type:      workflow.TypeAddResource,
		ServiceID: svc.ID,
		Resources: resources,
	})
	if err != nil {
		return Result{Intent: intent}, fmt.Errorf("agent: запуск операции: %w", err)
	}
	base := fmt.Sprintf("Добавляю ресурсы к сервису «%s» (slug %s)", svc.Name, svc.Slug)
	return a.waitAndReport(ctx, base, intent, op), nil
}

// waitAndReport ждёт терминального статуса операции и формирует Reply:
// отчёт из op.Result при active, текст ошибки при error, «операция выполняется»
// при таймауте/отмене ctx. Result.Operation — последний снимок операции.
func (a *Agent) waitAndReport(ctx context.Context, base string, intent llm.Intent, initial domain.Operation) Result {
	op := initial
	terminal := isTerminalStatus(op.Status)
	if !terminal {
		op, terminal = a.waitOperation(ctx, initial)
	}
	snapshot := op
	res := Result{Intent: intent, Operation: &snapshot}
	switch {
	case terminal && op.Status == domain.OpActive:
		res.Reply = base + fmt.Sprintf(" — операция %s завершена.\n%s", op.ID, reportFromResult(op.Result))
	case terminal && op.Status == domain.OpError:
		msg := strings.TrimSpace(op.Error)
		if msg == "" {
			msg = "неизвестная ошибка"
		}
		res.Reply = base + fmt.Sprintf(" — операция %s завершилась ошибкой: %s", op.ID, msg)
	case terminal:
		res.Reply = base + fmt.Sprintf(" — операция %s завершилась со статусом %s.", op.ID, op.Status)
	default:
		res.Reply = base + fmt.Sprintf(" — операция выполняется, id %s (статус: %s).", op.ID, op.Status)
	}
	return res
}

// waitOperation опрашивает операцию до терминального статуса, WaitTimeout или
// отмены ctx. Возвращает последний снимок и признак терминальности.
func (a *Agent) waitOperation(ctx context.Context, initial domain.Operation) (domain.Operation, bool) {
	last := initial
	deadline := time.NewTimer(a.waitTimeout)
	defer deadline.Stop()
	ticker := time.NewTicker(waitPollInterval)
	defer ticker.Stop()
	for {
		if op, err := a.store.GetOperation(initial.ID); err == nil {
			last = op
			if isTerminalStatus(op.Status) {
				return op, true
			}
		}
		select {
		case <-ctx.Done():
			return last, false
		case <-deadline.C:
			return last, false
		case <-ticker.C:
		}
	}
}

// isTerminalStatus — операция завершена (active/error/deleted).
func isTerminalStatus(st domain.OperationStatus) bool {
	switch st {
	case domain.OpActive, domain.OpError, domain.OpDeleted:
		return true
	default:
		return false
	}
}

// reportFromResult собирает человекочитаемый отчёт из Operation.Result.
func reportFromResult(res map[string]any) string {
	parts := make([]string, 0, 4)
	if msg := resultString(res, "message"); msg != "" {
		parts = append(parts, msg)
	}
	if addr := resultString(res, "address"); addr != "" {
		parts = append(parts, "Адрес: "+addr)
	}
	if eps := resultStrings(res, "endpoints"); len(eps) > 0 {
		parts = append(parts, "Ручки: "+strings.Join(eps, ", "))
	}
	if links := resultStrings(res, "links"); len(links) > 0 {
		parts = append(parts, "Ссылки: "+strings.Join(links, ", "))
	}
	if len(parts) == 0 {
		return "Операция завершена."
	}
	return strings.Join(parts, "\n")
}

// notFoundReply — ответ, если сервис для add_resource не найден в группе.
func notFoundReply(group domain.Group, services []domain.Service, want string) string {
	avail := make([]string, 0, len(services))
	for _, svc := range services {
		avail = append(avail, fmt.Sprintf("%s (%s)", svc.Name, svc.Slug))
	}
	hint := "Сервисов в группе пока нет."
	if len(avail) > 0 {
		hint = "Доступные сервисы: " + strings.Join(avail, ", ") + "."
	}
	want = strings.TrimSpace(want)
	if want == "" {
		return fmt.Sprintf("Не нашёл сервис в группе %s: уточните имя. %s", group.Name, hint)
	}
	return fmt.Sprintf("Не нашёл сервис «%s» в группе %s. %s", want, group.Name, hint)
}

// findServiceByName ищет сервис группы по slug или отображаемому имени
// (без учёта регистра).
func findServiceByName(services []domain.Service, name string) (domain.Service, bool) {
	name = strings.TrimSpace(name)
	if name == "" {
		return domain.Service{}, false
	}
	for _, svc := range services {
		if strings.EqualFold(svc.Slug, name) || strings.EqualFold(svc.Name, name) {
			return svc, true
		}
	}
	return domain.Service{}, false
}

// defaultSettingsSchema — схема типизированных настроек etcd для новых сервисов,
// создаваемых ИИ-помощником (валидные правила oneof/range/duration/size).
func defaultSettingsSchema() []domain.SettingSchema {
	return []domain.SettingSchema{
		{Key: "log.level", Type: domain.SettingString, Default: "info", Description: "Уровень логирования сервиса", Validation: "oneof:debug,info,warn,error"},
		{Key: "http.port", Type: domain.SettingInt, Default: "8080", Description: "Порт HTTP-сервера", Validation: "range:1024..65535"},
		{Key: "http.timeout", Type: domain.SettingDuration, Default: "30s", Description: "Таймаут обработки HTTP-запроса", Validation: "duration"},
		{Key: "cache.max_size", Type: domain.SettingSize, Default: "128Mi", Description: "Максимальный размер кэша", Validation: "size"},
	}
}

// buildResources переводит ресурсы из Intent в workflow.ResourceSpec:
// тип нормализуется (алиасы postgres/postgresql → postgres_db и т.п.),
// пустое имя заменяется на <slug>-db/-topic/-cache/-memcached,
// дубли (тип+имя) и пустые типы отбрасываются.
func buildResources(slug string, in []llm.ResourceRequest) []workflow.ResourceSpec {
	seen := make(map[string]bool, len(in))
	out := make([]workflow.ResourceSpec, 0, len(in))
	for _, r := range in {
		rt := normalizeResourceType(r.Type)
		if rt == "" {
			continue
		}
		name := sanitizeDisplayName(r.Name, maxResourceNameRunes)
		if name == "" {
			name = defaultResourceName(slug, rt)
		}
		key := string(rt) + "\x00" + name
		if seen[key] {
			continue
		}
		if len(out) >= maxResourcesPerRequest {
			break
		}
		seen[key] = true
		out = append(out, workflow.ResourceSpec{Type: rt, Name: name})
	}
	return out
}

// normalizeResourceType приводит тип ресурса из LLM к доменному значению.
// Строгий allowlist: только 4 управляемых типа ресурсов; распространённые
// алиасы нормализуются, всё остальное (включая cpu/ram и любые неизвестные
// строки из LLM) отбрасывается как "" — недоверенный вывод модели не должен
// протаскивать произвольные типы в workflow.
func normalizeResourceType(t string) domain.ResourceType {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "postgres", "postgresql", "postgres_db", "pg", "db", "бд":
		return domain.ResourcePostgres
	case "kafka", "kafka_topic", "topic", "топик":
		return domain.ResourceKafka
	case "redis", "редис":
		return domain.ResourceRedis
	case "memcached", "memcache", "мемкеш":
		return domain.ResourceMemcached
	default:
		return ""
	}
}

// defaultResourceName — имя ресурса по умолчанию: <slug>-db/-topic/-cache/-memcached.
func defaultResourceName(slug string, rt domain.ResourceType) string {
	if slug == "" {
		slug = defaultAgentName
	}
	switch rt {
	case domain.ResourcePostgres:
		return slug + "-db"
	case domain.ResourceKafka:
		return slug + "-topic"
	case domain.ResourceRedis:
		return slug + "-cache"
	case domain.ResourceMemcached:
		return slug + "-memcached"
	default:
		return slug + "-" + string(rt)
	}
}

// slugify приводит имя сервиса к slug: нижний регистр, [a-z0-9], разделитель '-'.
func slugify(name string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			lastDash = false
		default:
			if !lastDash && b.Len() > 0 {
				b.WriteByte('-')
				lastDash = true
			}
		}
	}
	return strings.Trim(b.String(), "-")
}

// uniqueSlug возвращает свободный slug: base, base-2, base-3, ...
// Пустой base заменяется на "new-service".
func uniqueSlug(base string, taken map[string]bool) string {
	if base == "" {
		base = defaultAgentName
	}
	if !taken[base] {
		return base
	}
	for i := 2; ; i++ {
		cand := fmt.Sprintf("%s-%d", base, i)
		if !taken[cand] {
			return cand
		}
	}
}

// resultString читает строковое поле из Operation.Result. Значение обрезается
// по краям, а пустая/пробельная строка считается отсутствующей (""), чтобы в
// отчёте не появлялись метки «Адрес: »/«Ручки: » с пустотой.
func resultString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	if s, ok := m[key].(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

// resultStrings читает слайс строк из Operation.Result ([]string или []any):
// не-строки и пустые/пробельные элементы отбрасываются, строки обрезаются по
// краям (пустой результат → nil, метка в отчёте не появляется).
func resultStrings(m map[string]any, key string) []string {
	if m == nil {
		return nil
	}
	out := make([]string, 0)
	switch v := m[key].(type) {
	case []string:
		for _, s := range v {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
	case []any:
		for _, x := range v {
			if s, ok := x.(string); ok {
				if s = strings.TrimSpace(s); s != "" {
					out = append(out, s)
				}
			}
		}
	default:
		return nil
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

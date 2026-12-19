package llm

import (
	"context"
	"regexp"
	"sort"
	"strings"
)

// StubLLM — детерминированный офлайн-клиент: разбирает сообщение правилами и
// регэкспами, без сетевых вызовов (режим демо по умолчанию).
type StubLLM struct{}

var _ Client = (*StubLLM)(nil)

// NewStub создаёт stub-клиент.
func NewStub() *StubLLM { return &StubLLM{} }

// Name возвращает имя реализации — "stub".
func (*StubLLM) Name() string { return "stub" }

const stubInfoReply = "Я — ИИ-помощник Gamma-IaaS. Умею создавать сервисы и добавлять ресурсы. " +
	"Например: «нужен новый сервис payments с постгресом» или «добавь billing-api memcached»."

var (
	// resourceKeywords — ключевые слова типов ресурсов (сравнение по нижнему регистру).
	resourceKeywords = []struct {
		typ      string
		keywords []string
	}{
		{"postgres_db", []string{"postgres", "постгрес", "постгре"}},
		{"kafka_topic", []string{"kafka", "кафк"}},
		{"redis", []string{"redis", "редис"}},
		{"memcached", []string{"memcached", "мемкеш"}},
	}

	// createMarkers — признаки запроса на создание сервиса (в нижнем регистре).
	createMarkers = []string{
		"новый сервис", "создай сервис", "создать сервис", "нужен сервис",
		"new service", "create service",
	}

	// addMarkers — признаки запроса на добавление ресурса.
	addMarkers = []string{"добавь", "добавить"}

	// addWordRe — английское "add" как отдельное слово (не "address").
	addWordRe = regexp.MustCompile(`(?i)\badd\b`)

	// serviceNameRe и namedRe — извлечение имени сервиса из текста запроса.
	serviceNameRe = regexp.MustCompile(`(?i)(?:сервис|service)\s+["'«]?([a-z][a-z0-9_-]*)`)
	namedRe       = regexp.MustCompile(`(?i)(?:назови|назвать|name it)\s+["'«]?([a-z][a-z0-9_-]*)`)

	// serviceInContextRe — строка groupContext вида «- Name (slug)».
	serviceInContextRe = regexp.MustCompile(`^\s*(?:[-*•]\s*)?(.+?)\s*\(([^()]+)\)\s*$`)

	// nameStopwords — служебные слова, которые не могут быть именем сервиса
	// (например, "create service with postgres" → имя не извлекается).
	nameStopwords = map[string]bool{
		"with": true, "and": true, "for": true, "the": true, "a": true, "an": true,
		"to": true, "on": true, "using": true, "plus": true, "new": true,
	}
)

// ParseIntent разбирает сообщение: определяет действие (create_service /
// add_resource / info), имя сервиса и ресурсы.
//   - ресурсы ищутся по ключевым словам и возвращаются в порядке упоминания,
//     без дублей;
//   - для add_resource имя сервиса ищется в groupContext (строки «Name (slug)»)
//     и возвращается slug найденного сервиса (или "", если не найден);
//   - для create_service имя извлекается из текста («сервис <name>»,
//     «назови <name>»), иначе "";
//   - иначе — Action "info" с подсказкой в Reply.
func (s *StubLLM) ParseIntent(ctx context.Context, groupContext, message string) (Intent, error) {
	if err := ctx.Err(); err != nil {
		return Intent{}, err
	}
	text := strings.ToLower(strings.TrimSpace(message))

	if containsAny(text, createMarkers) {
		return Intent{
			Action:      "create_service",
			ServiceName: extractCreateName(message),
			Resources:   detectResources(text),
		}, nil
	}
	if containsAny(text, addMarkers) || addWordRe.MatchString(text) {
		return Intent{
			Action:      "add_resource",
			ServiceName: matchServiceInContext(groupContext, message),
			Resources:   detectResources(text),
		}, nil
	}
	return Intent{Action: "info", Reply: stubInfoReply}, nil
}

// containsAny сообщает, содержит ли text (в нижнем регистре) любую из подстрок.
func containsAny(text string, subs []string) bool {
	for _, s := range subs {
		if strings.Contains(text, s) {
			return true
		}
	}
	return false
}

// detectResources находит упомянутые типы ресурсов в порядке первого упоминания.
func detectResources(text string) []ResourceRequest {
	type hit struct {
		typ string
		pos int
	}
	var hits []hit
	for _, rk := range resourceKeywords {
		pos := -1
		for _, kw := range rk.keywords {
			if i := strings.Index(text, kw); i >= 0 && (pos == -1 || i < pos) {
				pos = i
			}
		}
		if pos >= 0 {
			hits = append(hits, hit{typ: rk.typ, pos: pos})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].pos < hits[j].pos })
	out := make([]ResourceRequest, 0, len(hits))
	for _, h := range hits {
		out = append(out, ResourceRequest{Type: h.typ})
	}
	return out
}

// extractCreateName извлекает имя сервиса из текста запроса create_service.
func extractCreateName(message string) string {
	for _, re := range []*regexp.Regexp{serviceNameRe, namedRe} {
		if m := re.FindStringSubmatch(message); m != nil {
			if !nameStopwords[strings.ToLower(m[1])] {
				return m[1]
			}
		}
	}
	return ""
}

// matchServiceInContext ищет в сообщении упоминание сервиса из groupContext
// (по slug или отображаемому имени, без учёта регистра) и возвращает его slug.
// При нескольких совпадениях предпочтение — более раннему и более длинному.
func matchServiceInContext(groupContext, message string) string {
	text := strings.ToLower(message)
	best := ""
	bestPos, bestLen := -1, 0
	for _, svc := range parseContextServices(groupContext) {
		candidates := []struct{ needle, ret string }{
			{strings.ToLower(svc.slug), svc.slug},
			{strings.ToLower(svc.name), svc.slug},
		}
		for _, cand := range candidates {
			if cand.needle == "" {
				continue
			}
			pos := strings.Index(text, cand.needle)
			if pos < 0 {
				continue
			}
			if bestPos == -1 || pos < bestPos || (pos == bestPos && len(cand.needle) > bestLen) {
				best, bestPos, bestLen = cand.ret, pos, len(cand.needle)
			}
		}
	}
	return best
}

// ctxService — сервис, извлечённый из строки groupContext «Name (slug)».
type ctxService struct {
	name string
	slug string
}

// parseContextServices вытаскивает сервисы из groupContext (строки «Name (slug)»).
func parseContextServices(groupContext string) []ctxService {
	var out []ctxService
	for _, line := range strings.Split(groupContext, "\n") {
		m := serviceInContextRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		name := strings.TrimSpace(m[1])
		slug := strings.TrimSpace(m[2])
		if name == "" || slug == "" {
			continue
		}
		// Строки квот/заголовки не должны приниматься за сервис.
		if strings.ContainsAny(slug, " :/") {
			continue
		}
		out = append(out, ctxService{name: name, slug: slug})
	}
	return out
}

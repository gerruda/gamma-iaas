package onboarding

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSteps(t *testing.T) {
	steps := Steps()
	if len(steps) < 5 {
		t.Fatalf("Steps() = %d шагов, want >= 5", len(steps))
	}
	if len(steps) != 7 {
		t.Logf("Steps() = %d шагов (ожидалось 7 по сценарию тура)", len(steps))
	}

	byID := make(map[string]Step, len(steps))
	for i, st := range steps {
		if st.ID == "" {
			t.Errorf("шаг #%d: пустой ID", i)
		}
		if st.Title == "" {
			t.Errorf("шаг %s: пустой Title", st.ID)
		}
		if st.Text == "" {
			t.Errorf("шаг %s: пустой Text", st.ID)
		}
		if st.Target == "" {
			t.Errorf("шаг %s: пустой Target (CSS-селектор подсветки)", st.ID)
		}
		if st.Route == "" {
			t.Errorf("шаг %s: пустой Route", st.ID)
		}
		if !strings.HasPrefix(st.Route, "/") {
			t.Errorf("шаг %s: Route = %q, want начинается с /", st.ID, st.Route)
		}
		switch st.Action {
		case "", "click", "edit", "send":
		default:
			t.Errorf("шаг %s: недопустимый Action %q", st.ID, st.Action)
		}
		if _, dup := byID[st.ID]; dup {
			t.Errorf("дублирующийся ID шага %q", st.ID)
		}
		byID[st.ID] = st
	}

	// Обязательные шаги сценария (PLAN.md §9).
	for _, id := range []string{"welcome", "own-foreign", "open-service", "etcd", "logs", "resources", "ai"} {
		if _, ok := byID[id]; !ok {
			t.Errorf("в Steps() нет шага %q", id)
		}
	}

	// Ключевые шаги: target/route/action.
	want := []struct {
		id, target, route, action string
	}{
		{"welcome", ".hero", "/", ""},
		{"own-foreign", ".group-block", "/", ""},
		{"open-service", `a.card-title[href="/services/s-billing-api"]`, "/", "click"},
		{"etcd", "#etcd-root", "/services/s-billing-api", "edit"},
		{"logs", "#logs", "/services/s-billing-api", "click"},
		{"resources", "#resources", "/services/s-billing-api", ""},
		{"ai", "#ai", "/services/s-billing-api", "send"},
	}
	for _, w := range want {
		st, ok := byID[w.id]
		if !ok {
			continue // уже сообщили выше
		}
		if st.Target != w.target {
			t.Errorf("шаг %s: Target = %q, want %q", w.id, st.Target, w.target)
		}
		if st.Route != w.route {
			t.Errorf("шаг %s: Route = %q, want %q", w.id, st.Route, w.route)
		}
		if st.Action != w.action {
			t.Errorf("шаг %s: Action = %q, want %q", w.id, st.Action, w.action)
		}
	}
}

// TestStepsReturnsFreshSlice — Steps() возвращает новый слайс: мутация результата
// не влияет на следующий вызов (тур можно безопасно фильтровать/менять).
func TestStepsReturnsFreshSlice(t *testing.T) {
	first := Steps()
	if len(first) == 0 {
		t.Fatal("Steps() пуст")
	}
	origID := first[0].ID
	first[0].ID = "hacked"
	if again := Steps(); again[0].ID != origID {
		t.Fatalf("Steps() вернул общий слайс: после мутации ID = %q, want %q", again[0].ID, origID)
	}
}

func TestStepJSONTags(t *testing.T) {
	steps := Steps()
	byID := make(map[string]Step, len(steps))
	for _, st := range steps {
		byID[st.ID] = st
	}

	// Шаг без Action: пустые поля опускаются (omitempty), обязательные — присутствуют.
	welcome, ok := byID["welcome"]
	if !ok {
		t.Fatal("нет шага welcome")
	}
	raw, err := json.Marshal(welcome)
	if err != nil {
		t.Fatalf("json.Marshal(welcome): %v", err)
	}
	s := string(raw)
	for _, want := range []string{`"id":"welcome"`, `"title":`, `"text":`, `"target":".hero"`, `"route":"/"`} {
		if !strings.Contains(s, want) {
			t.Errorf("JSON шага welcome не содержит %s: %s", want, s)
		}
	}
	if strings.Contains(s, `"action"`) {
		t.Errorf("пустой Action должен опускаться (omitempty): %s", s)
	}

	// Шаг с Action: поле сериализуется и читается обратно.
	etcd, ok := byID["etcd"]
	if !ok {
		t.Fatal("нет шага etcd")
	}
	raw, err = json.Marshal(etcd)
	if err != nil {
		t.Fatalf("json.Marshal(etcd): %v", err)
	}
	if !strings.Contains(string(raw), `"action":"edit"`) {
		t.Errorf("JSON шага etcd без action=edit: %s", raw)
	}
	var decoded Step
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("json.Unmarshal(etcd): %v", err)
	}
	if decoded != etcd {
		t.Fatalf("roundtrip шага etcd: got %+v, want %+v", decoded, etcd)
	}
}

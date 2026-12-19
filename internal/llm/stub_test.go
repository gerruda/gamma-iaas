package llm

import (
	"context"
	"errors"
	"testing"
)

const testGroupContext = `Сервисы группы team-billing:
- Billing API (billing-api)
- Billing Worker (billing-worker)
Квоты группы team-billing:
- cpu: 0/32
- kafka_topic: 1/10
- redis: 2/3
`

func TestStubName(t *testing.T) {
	if got := NewStub().Name(); got != "stub" {
		t.Fatalf("StubLLM.Name() = %q, want stub", got)
	}
}

func TestStubParseIntent(t *testing.T) {
	ctx := context.Background()
	stub := NewStub()

	cases := []struct {
		name          string
		message       string
		wantAction    string
		wantService   string
		wantResources []string
	}{
		{
			name:          "новый сервис с постгресом",
			message:       "нужен новый сервис с постгресом",
			wantAction:    "create_service",
			wantService:   "",
			wantResources: []string{"postgres_db"},
		},
		{
			name:          "добавь billing-api memcached",
			message:       "добавь billing-api memcached",
			wantAction:    "add_resource",
			wantService:   "billing-api",
			wantResources: []string{"memcached"},
		},
		{
			name:          "создай сервис payments с postgres и redis",
			message:       "создай сервис payments с postgres и redis",
			wantAction:    "create_service",
			wantService:   "payments",
			wantResources: []string{"postgres_db", "redis"},
		},
		{
			name:        "привет → info",
			message:     "привет",
			wantAction:  "info",
			wantService: "",
		},
		{
			name:          "добавь по отображаемому имени",
			message:       "добавь Billing API redis",
			wantAction:    "add_resource",
			wantService:   "billing-api",
			wantResources: []string{"redis"},
		},
		{
			name:          "кафка и мемкеш по-русски",
			message:       "нужен сервис с кафкой и мемкешем",
			wantAction:    "create_service",
			wantService:   "",
			wantResources: []string{"kafka_topic", "memcached"},
		},
		{
			name:          "add_resource без имени сервиса",
			message:       "добавь memcached",
			wantAction:    "add_resource",
			wantService:   "",
			wantResources: []string{"memcached"},
		},
		{
			name:          "английский create service",
			message:       "create new service orders with postgres",
			wantAction:    "create_service",
			wantService:   "orders",
			wantResources: []string{"postgres_db"},
		},
		{
			name:          "английский add",
			message:       "add redis to billing-worker",
			wantAction:    "add_resource",
			wantService:   "billing-worker",
			wantResources: []string{"redis"},
		},
		{
			name:          "порядок ресурсов как в тексте",
			message:       "нужен сервис с redis и postgres",
			wantAction:    "create_service",
			wantService:   "",
			wantResources: []string{"redis", "postgres_db"},
		},
		{
			name:          "имя через «назови»",
			message:       "создай сервис и назови payments",
			wantAction:    "create_service",
			wantService:   "payments",
			wantResources: nil,
		},
		{
			name:        "сервис без ресурсов",
			message:     "создай сервис notifications",
			wantAction:  "create_service",
			wantService: "notifications",
		},
		{
			name:          "постгре (усечённая форма)",
			message:       "нужен новый сервис с постгре",
			wantAction:    "create_service",
			wantService:   "",
			wantResources: []string{"postgres_db"},
		},
		{
			name:          "kafka по-английски",
			message:       "создай сервис events с kafka",
			wantAction:    "create_service",
			wantService:   "events",
			wantResources: []string{"kafka_topic"},
		},
		{
			name:          "мемкеш по-русски в add_resource",
			message:       "добавь billing-api мемкеш",
			wantAction:    "add_resource",
			wantService:   "billing-api",
			wantResources: []string{"memcached"},
		},
		{
			name:          "service with не становится именем",
			message:       "create service with postgres",
			wantAction:    "create_service",
			wantService:   "",
			wantResources: []string{"postgres_db"},
		},
		{
			name:          "нужно добавить redis",
			message:       "нужно добавить billing-worker memcached",
			wantAction:    "add_resource",
			wantService:   "billing-worker",
			wantResources: []string{"memcached"},
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			intent, err := stub.ParseIntent(ctx, testGroupContext, c.message)
			if err != nil {
				t.Fatalf("ParseIntent(%q): %v", c.message, err)
			}
			if intent.Action != c.wantAction {
				t.Fatalf("Action = %q, want %q", intent.Action, c.wantAction)
			}
			if intent.ServiceName != c.wantService {
				t.Fatalf("ServiceName = %q, want %q", intent.ServiceName, c.wantService)
			}
			got := make([]string, 0, len(intent.Resources))
			for _, r := range intent.Resources {
				got = append(got, r.Type)
			}
			if len(got) != len(c.wantResources) {
				t.Fatalf("Resources = %v, want %v", got, c.wantResources)
			}
			for i := range got {
				if got[i] != c.wantResources[i] {
					t.Fatalf("Resources = %v, want %v", got, c.wantResources)
				}
			}
			if intent.Action == "info" && intent.Reply == "" {
				t.Error("info: пустой Reply (ожидалась подсказка)")
			}
		})
	}
}

func TestStubResourcesDeduplicated(t *testing.T) {
	stub := NewStub()
	intent, err := stub.ParseIntent(context.Background(), testGroupContext, "создай сервис dup с postgres и постгресом и redis")
	if err != nil {
		t.Fatalf("ParseIntent: %v", err)
	}
	if len(intent.Resources) != 2 || intent.Resources[0].Type != "postgres_db" || intent.Resources[1].Type != "redis" {
		t.Fatalf("Resources = %+v, want [postgres_db redis] без дублей", intent.Resources)
	}
}

func TestStubContextCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := NewStub().ParseIntent(ctx, testGroupContext, "привет"); !errors.Is(err, context.Canceled) {
		t.Fatalf("ParseIntent(canceled ctx) err = %v, want context.Canceled", err)
	}
}

func TestStubEmptyContextAndMessage(t *testing.T) {
	stub := NewStub()
	intent, err := stub.ParseIntent(context.Background(), "", "")
	if err != nil {
		t.Fatalf("ParseIntent(empty): %v", err)
	}
	if intent.Action != "info" {
		t.Fatalf("Action = %q, want info", intent.Action)
	}
	if len(intent.Resources) != 0 {
		t.Fatalf("Resources = %+v, want пусто", intent.Resources)
	}
}

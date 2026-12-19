package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNewDispatch(t *testing.T) {
	t.Run("stub by provider", func(t *testing.T) {
		c, err := New(Config{Provider: "stub"})
		if err != nil {
			t.Fatalf("New(stub): %v", err)
		}
		if c.Name() != "stub" {
			t.Fatalf("Name = %q, want stub", c.Name())
		}
		if _, ok := c.(*StubLLM); !ok {
			t.Fatalf("New(stub) = %T, want *StubLLM", c)
		}
	})
	t.Run("empty provider defaults to stub", func(t *testing.T) {
		c, err := New(Config{})
		if err != nil || c.Name() != "stub" {
			t.Fatalf("New(empty) = %v, %v, want stub", c, err)
		}
	})
	t.Run("qwen requires api key", func(t *testing.T) {
		if _, err := New(Config{Provider: "qwen"}); err == nil {
			t.Fatal("New(qwen без ключа): want error")
		}
		if _, err := New(Config{Provider: "qwen", APIKey: "   "}); err == nil {
			t.Fatal("New(qwen с пустым ключом): want error")
		}
	})
	t.Run("qwen with key", func(t *testing.T) {
		c, err := New(Config{Provider: "qwen", APIKey: "k"})
		if err != nil {
			t.Fatalf("New(qwen): %v", err)
		}
		if c.Name() != "qwen" {
			t.Fatalf("Name = %q, want qwen", c.Name())
		}
		q, ok := c.(*QwenLLM)
		if !ok {
			t.Fatalf("New(qwen) = %T, want *QwenLLM", c)
		}
		if q.baseURL != defaultQwenBaseURL || q.model != defaultQwenModel {
			t.Fatalf("defaults: baseURL=%q model=%q", q.baseURL, q.model)
		}
	})
	t.Run("unknown provider", func(t *testing.T) {
		if _, err := New(Config{Provider: "gpt"}); err == nil {
			t.Fatal("New(unknown): want error")
		}
	})
	t.Run("NewStub and NewQwen constructors", func(t *testing.T) {
		if NewStub().Name() != "stub" {
			t.Fatal("NewStub().Name() != stub")
		}
		if _, err := NewQwen(Config{}); err == nil {
			t.Fatal("NewQwen без ключа: want error")
		}
		if q, err := NewQwen(Config{APIKey: "k"}); err != nil || q.Name() != "qwen" {
			t.Fatalf("NewQwen = %v, %v", q, err)
		}
	})
}

func TestQwenParseIntent(t *testing.T) {
	var (
		gotPath   string
		gotMethod string
		gotAuth   string
		gotBody   map[string]any
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotMethod = r.Method
		gotAuth = r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		w.Header().Set("Content-Type", "application/json")
		// content — JSON-строка с вложенным JSON-ответом (как у OpenAI-совместимых API).
		_, _ = io.WriteString(w, `{"id":"chatcmpl-1","choices":[{"index":0,"message":{"role":"assistant","content":"{\"action\":\"create_service\",\"service_name\":\"payments\",\"resources\":[{\"type\":\"postgres_db\"},{\"type\":\"redis\"}]}"}}]}`)
	}))
	defer srv.Close()

	q, err := NewQwen(Config{BaseURL: srv.URL, APIKey: "secret-key", Model: "qwen-test"})
	if err != nil {
		t.Fatalf("NewQwen: %v", err)
	}
	const groupContext = "Сервисы группы team-billing:\n- Billing API (billing-api)"
	const message = "создай сервис payments с постгресом и redis"

	intent, err := q.ParseIntent(context.Background(), groupContext, message)
	if err != nil {
		t.Fatalf("ParseIntent: %v", err)
	}
	if intent.Action != "create_service" || intent.ServiceName != "payments" {
		t.Fatalf("intent = %+v", intent)
	}
	if len(intent.Resources) != 2 || intent.Resources[0].Type != "postgres_db" || intent.Resources[1].Type != "redis" {
		t.Fatalf("resources = %+v", intent.Resources)
	}

	// Запрос к /chat/completions.
	if gotMethod != http.MethodPost || gotPath != "/chat/completions" {
		t.Fatalf("request = %s %s, want POST /chat/completions", gotMethod, gotPath)
	}
	if gotAuth != "Bearer secret-key" {
		t.Fatalf("Authorization = %q, want Bearer secret-key", gotAuth)
	}
	if gotBody["model"] != "qwen-test" {
		t.Fatalf("model = %v, want qwen-test", gotBody["model"])
	}
	rf, ok := gotBody["response_format"].(map[string]any)
	if !ok || rf["type"] != "json_object" {
		t.Fatalf("response_format = %v, want {type: json_object}", gotBody["response_format"])
	}
	msgs, ok := gotBody["messages"].([]any)
	if !ok || len(msgs) != 2 {
		t.Fatalf("messages = %v, want system+user", gotBody["messages"])
	}
	sys, _ := msgs[0].(map[string]any)
	usr, _ := msgs[1].(map[string]any)
	if sys["role"] != "system" || usr["role"] != "user" {
		t.Fatalf("roles = %v / %v, want system / user", sys["role"], usr["role"])
	}
	sysContent, _ := sys["content"].(string)
	usrContent, _ := usr["content"].(string)
	for _, want := range []string{"JSON", "create_service", "add_resource", "info", "postgres_db", "service_name"} {
		if !strings.Contains(sysContent, want) {
			t.Errorf("system prompt не содержит %q: %s", want, sysContent)
		}
	}
	if !strings.Contains(usrContent, groupContext) || !strings.Contains(usrContent, message) {
		t.Errorf("user content = %q, want groupContext и message", usrContent)
	}
}

func TestQwenMarkdownFences(t *testing.T) {
	cases := []struct {
		name    string
		content string
		want    string
	}{
		{
			name:    "fenced json",
			content: "```json\n{\"action\":\"add_resource\",\"service_name\":\"billing-api\",\"resources\":[{\"type\":\"memcached\"}]}\n```",
			want:    "add_resource",
		},
		{
			name:    "fenced no language",
			content: "```\n{\"action\":\"info\",\"reply\":\"Привет!\"}\n```",
			want:    "info",
		},
		{
			name:    "plain json with surrounding spaces",
			content: "  {\"action\":\"create_service\",\"service_name\":\"orders\"}  ",
			want:    "create_service",
		},
		{
			name:    "fenced json with leading text fence on same line",
			content: "```json {\"action\":\"info\"}```",
			want:    "info",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				resp := map[string]any{
					"choices": []map[string]any{
						{"message": map[string]any{"role": "assistant", "content": c.content}},
					},
				}
				_ = json.NewEncoder(w).Encode(resp)
			}))
			defer srv.Close()
			q, err := NewQwen(Config{BaseURL: srv.URL + "/", APIKey: "k"})
			if err != nil {
				t.Fatalf("NewQwen: %v", err)
			}
			intent, err := q.ParseIntent(context.Background(), "ctx", "msg")
			if err != nil {
				t.Fatalf("ParseIntent(%s): %v", c.name, err)
			}
			if intent.Action != c.want {
				t.Fatalf("Action = %q, want %q", intent.Action, c.want)
			}
		})
	}
}

func TestQwenErrors(t *testing.T) {
	ctx := context.Background()

	t.Run("non-200 status", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"error":{"message":"internal boom"}}`)
		}))
		defer srv.Close()
		q, _ := NewQwen(Config{BaseURL: srv.URL, APIKey: "k"})
		_, err := q.ParseIntent(ctx, "ctx", "msg")
		if err == nil {
			t.Fatal("want error при HTTP 500")
		}
		if !strings.Contains(err.Error(), "500") {
			t.Errorf("err = %v, want упоминание статуса 500", err)
		}
	})

	t.Run("401 unauthorized", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":{"message":"invalid api key"}}`)
		}))
		defer srv.Close()
		q, _ := NewQwen(Config{BaseURL: srv.URL, APIKey: "bad"})
		if _, err := q.ParseIntent(ctx, "ctx", "msg"); err == nil {
			t.Fatal("want error при HTTP 401")
		}
	})

	t.Run("malformed envelope", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `not-json`)
		}))
		defer srv.Close()
		q, _ := NewQwen(Config{BaseURL: srv.URL, APIKey: "k"})
		if _, err := q.ParseIntent(ctx, "ctx", "msg"); err == nil {
			t.Fatal("want error при битом конверте ответа")
		}
	})

	t.Run("empty choices", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"choices":[]}`)
		}))
		defer srv.Close()
		q, _ := NewQwen(Config{BaseURL: srv.URL, APIKey: "k"})
		if _, err := q.ParseIntent(ctx, "ctx", "msg"); err == nil {
			t.Fatal("want error при пустом choices")
		}
	})

	t.Run("invalid intent json in content", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"это не JSON"}}]}`)
		}))
		defer srv.Close()
		q, _ := NewQwen(Config{BaseURL: srv.URL, APIKey: "k"})
		if _, err := q.ParseIntent(ctx, "ctx", "msg"); err == nil {
			t.Fatal("want error при невалидном JSON в content")
		}
	})

	t.Run("connection error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		url := srv.URL
		srv.Close() // сервер уже недоступен
		q, _ := NewQwen(Config{BaseURL: url, APIKey: "k"})
		if _, err := q.ParseIntent(ctx, "ctx", "msg"); err == nil {
			t.Fatal("want error при недоступном сервере")
		}
	})

	t.Run("canceled context", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		}))
		defer srv.Close()
		q, _ := NewQwen(Config{BaseURL: srv.URL, APIKey: "k"})
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := q.ParseIntent(canceled, "ctx", "msg"); !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	})
}

func TestQwenCustomHTTPClient(t *testing.T) {
	used := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"{\"action\":\"info\"}"}}]}`)
	}))
	defer srv.Close()
	q, err := NewQwen(Config{
		BaseURL: srv.URL,
		APIKey:  "k",
		HTTPClient: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			used = true
			return http.DefaultTransport.RoundTrip(req)
		})},
	})
	if err != nil {
		t.Fatalf("NewQwen: %v", err)
	}
	if _, err := q.ParseIntent(context.Background(), "ctx", "msg"); err != nil {
		t.Fatalf("ParseIntent: %v", err)
	}
	if !used {
		t.Fatal("кастомный HTTPClient не использован")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

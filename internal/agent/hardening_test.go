package agent

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"gamma-iaas/internal/domain"
	"gamma-iaas/internal/llm"
)

// TestHardeningUnknownResourceTypesDropped: недоверенный вывод LLM с неизвестными
// типами ресурсов (firewall/cpu/ram) не протаскивает их в workflow.
func TestHardeningUnknownResourceTypesDropped(t *testing.T) {
	fake := &fakeLLM{intent: llm.Intent{
		Action:      "create_service",
		ServiceName: "payments",
		Resources: []llm.ResourceRequest{
			{Type: "firewall", Name: "fw"},
			{Type: "cpu", Name: "cores"},
			{Type: "ram", Name: "gb"},
			{Type: "postgres"},
		},
	}}
	ag, st := newHarness(t, func(o *Options) { o.LLM = fake })
	res, err := ag.Handle(context.Background(), billingLead, billingMS(), "g-billing", "создай сервис")
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if res.Operation == nil || res.Operation.Status != domain.OpActive {
		t.Fatalf("operation = %+v", res.Operation)
	}
	resources, err := st.ListResourcesByService(res.Operation.ServiceID)
	if err != nil {
		t.Fatalf("ListResourcesByService: %v", err)
	}
	if len(resources) != 1 || resources[0].Type != domain.ResourcePostgres {
		t.Fatalf("resources = %+v, want only postgres_db", resources)
	}
}

// TestHardeningAddResourceUnknownOnly: если LLM вернул только неизвестные типы,
// агент не запускает операцию, а просит уточнить.
func TestHardeningAddResourceUnknownOnly(t *testing.T) {
	fake := &fakeLLM{intent: llm.Intent{
		Action:      "add_resource",
		ServiceName: "billing-api",
		Resources:   []llm.ResourceRequest{{Type: "firewall"}},
	}}
	ag, st := newHarness(t, func(o *Options) { o.LLM = fake })
	before := countOps(t, st, "g-billing")
	res, err := ag.Handle(context.Background(), billingLead, billingMS(), "g-billing", "добавь firewall")
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if res.Operation != nil {
		t.Fatalf("operation must be nil, got %+v", res.Operation)
	}
	if !strings.Contains(res.Reply, "Уточните") {
		t.Fatalf("Reply = %q, want уточнение", res.Reply)
	}
	if got := countOps(t, st, "g-billing"); got != before {
		t.Fatalf("operations = %d, want %d", got, before)
	}
}

// TestHardeningMessageTooLong: слишком длинное сообщение отклоняется до вызова LLM.
func TestHardeningMessageTooLong(t *testing.T) {
	ag, _ := newHarness(t)
	_, err := ag.Handle(context.Background(), billingLead, billingMS(), "g-billing", strings.Repeat("a", maxMessageRunes+1))
	if err == nil || !strings.Contains(err.Error(), "слишком длинное") {
		t.Fatalf("err = %v, want ошибку про длину сообщения", err)
	}
}

// TestHardeningServiceNameSanitized: имя из LLM очищается от управляющих
// символов и ограничивается по длине.
func TestHardeningServiceNameSanitized(t *testing.T) {
	fake := &fakeLLM{intent: llm.Intent{
		Action:      "create_service",
		ServiceName: "  pay\nments\t" + strings.Repeat("x", 100),
	}}
	ag, st := newHarness(t, func(o *Options) { o.LLM = fake })
	res, err := ag.Handle(context.Background(), billingLead, billingMS(), "g-billing", "создай сервис")
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if res.Operation == nil {
		t.Fatalf("no operation: %q", res.Reply)
	}
	svc, err := st.GetService(res.Operation.ServiceID)
	if err != nil {
		t.Fatalf("GetService: %v", err)
	}
	if strings.ContainsAny(svc.Name, "\n\t\r") {
		t.Fatalf("name contains control chars: %q", svc.Name)
	}
	if utf8.RuneCountInString(svc.Name) > maxServiceNameRunes {
		t.Fatalf("name length = %d, want <= %d", utf8.RuneCountInString(svc.Name), maxServiceNameRunes)
	}
}

// TestHardeningResourcesCap: число ресурсов в запросе ограничено maxResourcesPerRequest.
func TestHardeningResourcesCap(t *testing.T) {
	res := make([]llm.ResourceRequest, 0, 12)
	for i := 1; i <= 9; i++ {
		res = append(res, llm.ResourceRequest{Type: "kafka", Name: fmt.Sprintf("k%d", i)})
	}
	res = append(res,
		llm.ResourceRequest{Type: "memcached", Name: "m1"},
		llm.ResourceRequest{Type: "memcached", Name: "m2"},
		llm.ResourceRequest{Type: "redis", Name: "r1"},
	)
	fake := &fakeLLM{intent: llm.Intent{Action: "create_service", ServiceName: "capped", Resources: res}}
	ag, st := newHarness(t, func(o *Options) { o.LLM = fake })
	out, err := ag.Handle(context.Background(), billingLead, billingMS(), "g-billing", "создай сервис")
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if out.Operation == nil || out.Operation.Status != domain.OpActive {
		t.Fatalf("operation = %+v (reply=%q)", out.Operation, out.Reply)
	}
	list, err := st.ListResourcesByService(out.Operation.ServiceID)
	if err != nil {
		t.Fatalf("ListResourcesByService: %v", err)
	}
	if len(list) != maxResourcesPerRequest {
		t.Fatalf("resources = %d, want %d", len(list), maxResourcesPerRequest)
	}
}

// TestHardeningResourceNameSanitized: имена ресурсов из LLM очищаются от
// управляющих символов и ограничиваются по длине.
func TestHardeningResourceNameSanitized(t *testing.T) {
	badName := "  my\nres\t" + strings.Repeat("x", 100)
	fake := &fakeLLM{intent: llm.Intent{
		Action:      "add_resource",
		ServiceName: "billing-api",
		Resources:   []llm.ResourceRequest{{Type: "redis", Name: badName}},
	}}
	ag, st := newHarness(t, func(o *Options) { o.LLM = fake })
	res, err := ag.Handle(context.Background(), billingLead, billingMS(), "g-billing", "добавь redis")
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if res.Operation == nil || res.Operation.Status != domain.OpActive {
		t.Fatalf("operation = %+v (reply=%q)", res.Operation, res.Reply)
	}
	list, err := st.ListResourcesByService("s-billing-api")
	if err != nil {
		t.Fatalf("ListResourcesByService: %v", err)
	}
	found := false
	for _, r := range list {
		if r.Type == domain.ResourceRedis && strings.HasPrefix(r.Name, "my res") {
			found = true
			if strings.ContainsAny(r.Name, "\n\t\r") {
				t.Fatalf("control chars in resource name: %q", r.Name)
			}
			if utf8.RuneCountInString(r.Name) > maxResourceNameRunes {
				t.Fatalf("resource name length = %d, want <= %d", utf8.RuneCountInString(r.Name), maxResourceNameRunes)
			}
		}
	}
	if !found {
		t.Fatalf("sanitized resource not found: %+v", list)
	}
}

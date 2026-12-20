package agent

import (
	"context"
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

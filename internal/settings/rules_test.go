package settings

import (
	"errors"
	"strings"
	"testing"

	"gamma-iaas/internal/domain"
)

// ruleSchema — схема с правилом Validation (или без него).
func ruleSchema(key string, typ domain.SettingType, validation string) domain.SettingSchema {
	return domain.SettingSchema{Key: key, Type: typ, Validation: validation}
}

// wantRuleValid — значение проходит Validate, Normalize возвращает wantNorm,
// а нормализованное значение снова валидно.
func wantRuleValid(t *testing.T, s domain.SettingSchema, value, wantNorm string) {
	t.Helper()
	if err := Validate(s, value); err != nil {
		t.Fatalf("Validate(%q, %q) = %v, want nil", s.Key, value, err)
	}
	norm, err := Normalize(s, value)
	if err != nil {
		t.Fatalf("Normalize(%q, %q) = %v, want nil", s.Key, value, err)
	}
	if norm != wantNorm {
		t.Fatalf("Normalize(%q, %q) = %q, want %q", s.Key, value, norm, wantNorm)
	}
	if err := Validate(s, norm); err != nil {
		t.Fatalf("Validate(normalized %q) = %v, want nil", norm, err)
	}
}

// wantRuleInvalid — значение отклоняется Validate и Normalize; ошибка оборачивает
// ErrInvalid и содержит ключ настройки.
func wantRuleInvalid(t *testing.T, s domain.SettingSchema, value string) error {
	t.Helper()
	err := Validate(s, value)
	if err == nil {
		t.Fatalf("Validate(%q, %q) = nil, want error", s.Key, value)
	}
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("Validate(%q, %q) err = %v, want wrapping ErrInvalid", s.Key, value, err)
	}
	if s.Key != "" && !strings.Contains(err.Error(), s.Key) {
		t.Fatalf("error %q does not mention key %q", err.Error(), s.Key)
	}
	norm, nerr := Normalize(s, value)
	if nerr == nil {
		t.Fatalf("Normalize(%q, %q) = %q, nil, want error", s.Key, value, norm)
	}
	if !errors.Is(nerr, ErrInvalid) {
		t.Fatalf("Normalize(%q, %q) err = %v, want wrapping ErrInvalid", s.Key, value, nerr)
	}
	if norm != "" {
		t.Fatalf("Normalize(%q, %q) on error = %q, want empty string", s.Key, value, norm)
	}
	return err
}

func TestRuleOneOf(t *testing.T) {
	t.Run("string", func(t *testing.T) {
		s := ruleSchema("log.level", domain.SettingString, "oneof:debug,info,warn,error")
		for _, v := range []string{"debug", "info", "warn", "error"} {
			wantRuleValid(t, s, v, v)
		}
		for _, v := range []string{"verbose", "INFO", " info", "info ", "trace"} {
			wantRuleInvalid(t, s, v)
		}
		err := Validate(s, "verbose")
		if !strings.Contains(err.Error(), "oneof") || !strings.Contains(err.Error(), "log.level") {
			t.Errorf("error %q should mention oneof and key", err.Error())
		}
		if msg := err.Error(); !strings.Contains(msg, "debug") || !strings.Contains(msg, "error") {
			t.Errorf("error %q should list allowed values", msg)
		}
	})

	t.Run("int compares normalized value", func(t *testing.T) {
		s := ruleSchema("workers.count", domain.SettingInt, "oneof:1,2,3")
		wantRuleValid(t, s, "1", "1")
		wantRuleValid(t, s, "2", "2")
		wantRuleValid(t, s, "3", "3")
		wantRuleValid(t, s, "+2", "2") // Normalize → "2", он есть в списке
		wantRuleValid(t, s, "003", "3")
		wantRuleInvalid(t, s, "4")
		wantRuleInvalid(t, s, "0")
		wantRuleInvalid(t, s, "-1")
	})

	t.Run("float compares normalized value", func(t *testing.T) {
		s := ruleSchema("rate", domain.SettingFloat, "oneof:1.0,2.5")
		wantRuleValid(t, s, "1", "1")   // "1" == Normalize("1.0")
		wantRuleValid(t, s, "1.0", "1") // items нормализуются: 1.0 → 1
		wantRuleValid(t, s, "2.50", "2.5")
		wantRuleInvalid(t, s, "3")
		wantRuleInvalid(t, s, "2")
	})

	t.Run("bool", func(t *testing.T) {
		s := ruleSchema("flag", domain.SettingBool, "oneof:true")
		wantRuleValid(t, s, "true", "true")
		wantRuleInvalid(t, s, "false")
		wantRuleInvalid(t, s, "TRUE") // отклоняется уже по типу
	})

	t.Run("spaces around list items", func(t *testing.T) {
		s := ruleSchema("mode", domain.SettingString, "oneof: a, b ")
		wantRuleValid(t, s, "a", "a")
		wantRuleValid(t, s, "b", "b")
		wantRuleInvalid(t, s, "c")
		wantRuleInvalid(t, s, " a") // значение string не обрезается
	})

	t.Run("empty list is ignored as malformed hint", func(t *testing.T) {
		s := ruleSchema("mode", domain.SettingString, "oneof:")
		wantRuleValid(t, s, "anything", "anything")
		wantRuleInvalid(t, s, "") // правило игнорируется, но тип string не пускает пустое
	})
}

func TestRuleRange(t *testing.T) {
	t.Run("int inclusive bounds", func(t *testing.T) {
		s := ruleSchema("http.port", domain.SettingInt, "range:1024..65535")
		wantRuleValid(t, s, "1024", "1024") // нижняя граница включительно
		wantRuleValid(t, s, "8080", "8080")
		wantRuleValid(t, s, "65535", "65535") // верхняя граница включительно
		wantRuleValid(t, s, "+2048", "2048")
		wantRuleInvalid(t, s, "1023")
		wantRuleInvalid(t, s, "65536")
		wantRuleInvalid(t, s, "0")
		wantRuleInvalid(t, s, "-1")
		wantRuleInvalid(t, s, "abc") // ошибка типа
	})

	t.Run("float inclusive bounds", func(t *testing.T) {
		s := ruleSchema("risk.var.confidence", domain.SettingFloat, "range:0..1")
		wantRuleValid(t, s, "0", "0")
		wantRuleValid(t, s, "0.0", "0")
		wantRuleValid(t, s, "0.99", "0.99")
		wantRuleValid(t, s, "1", "1")
		wantRuleValid(t, s, "1.0", "1")
		wantRuleValid(t, s, "1e0", "1")
		wantRuleInvalid(t, s, "-0.001")
		wantRuleInvalid(t, s, "-1")
		wantRuleInvalid(t, s, "1.0001")
		wantRuleInvalid(t, s, "2")
	})

	t.Run("float bounds written as decimals", func(t *testing.T) {
		s := ruleSchema("retry.factor", domain.SettingFloat, "range:1.0..10.0")
		wantRuleValid(t, s, "1", "1")
		wantRuleValid(t, s, "1.0", "1")
		wantRuleValid(t, s, "1.5", "1.5")
		wantRuleValid(t, s, "10", "10")
		wantRuleValid(t, s, "10.0", "10")
		wantRuleInvalid(t, s, "0.999")
		wantRuleInvalid(t, s, "10.01")
	})

	t.Run("int accepts integer-valued float bounds", func(t *testing.T) {
		s := ruleSchema("workers.count", domain.SettingInt, "range:1.0..10.0")
		wantRuleValid(t, s, "1", "1")
		wantRuleValid(t, s, "10", "10")
		wantRuleValid(t, s, "5", "5")
		wantRuleInvalid(t, s, "0")
		wantRuleInvalid(t, s, "11")
	})

	t.Run("int rejects non-integer bounds as malformed hint", func(t *testing.T) {
		// Для int границы обязаны быть целыми; нецелые границы — некорректное
		// правило, оно игнорируется (как неизвестное).
		s := ruleSchema("workers.count", domain.SettingInt, "range:1.5..10.5")
		wantRuleValid(t, s, "5", "5")
		wantRuleValid(t, s, "100", "100")
		wantRuleValid(t, s, "-7", "-7")
	})

	t.Run("malformed range is ignored", func(t *testing.T) {
		for _, rule := range []string{"range:", "range:abc..10", "range:1..abc", "range:10..1", "range:1", "range:1..2..3"} {
			s := ruleSchema("http.port", domain.SettingInt, rule)
			if err := Validate(s, "5"); err != nil {
				t.Errorf("rule %q: Validate(5) = %v, want nil (правило игнорируется)", rule, err)
			}
			if err := Validate(s, "not-int"); !errors.Is(err, ErrInvalid) {
				t.Errorf("rule %q: Validate(not-int) = %v, want ErrInvalid (тип всё ещё проверяется)", rule, err)
			}
		}
	})

	t.Run("range on non-numeric type is ignored", func(t *testing.T) {
		s := ruleSchema("mode", domain.SettingString, "range:1..10")
		wantRuleValid(t, s, "abc", "abc")
	})
}

func TestRuleMinMax(t *testing.T) {
	t.Run("int min", func(t *testing.T) {
		s := ruleSchema("risk.max.position", domain.SettingInt, "min:0")
		wantRuleValid(t, s, "0", "0")
		wantRuleValid(t, s, "1", "1")
		wantRuleValid(t, s, "1000000", "1000000")
		wantRuleInvalid(t, s, "-1")
		wantRuleInvalid(t, s, "-1000000")
	})

	t.Run("int max", func(t *testing.T) {
		s := ruleSchema("limit", domain.SettingInt, "max:100")
		wantRuleValid(t, s, "100", "100")
		wantRuleValid(t, s, "0", "0")
		wantRuleValid(t, s, "-5", "-5")
		wantRuleInvalid(t, s, "101")
	})

	t.Run("float min and max", func(t *testing.T) {
		sMin := ruleSchema("rate.limit.rps", domain.SettingFloat, "min:0")
		wantRuleValid(t, sMin, "0", "0")
		wantRuleValid(t, sMin, "25.5", "25.5")
		wantRuleInvalid(t, sMin, "-0.1")

		sMax := ruleSchema("rate.max", domain.SettingFloat, "max:2.5")
		wantRuleValid(t, sMax, "2.5", "2.5")
		wantRuleValid(t, sMax, "2.499", "2.499")
		wantRuleInvalid(t, sMax, "2.5001")
	})

	t.Run("min and max together", func(t *testing.T) {
		s := ruleSchema("workers.count", domain.SettingInt, "min:1;max:10")
		wantRuleValid(t, s, "1", "1")
		wantRuleValid(t, s, "10", "10")
		wantRuleValid(t, s, "5", "5")
		wantRuleInvalid(t, s, "0")
		wantRuleInvalid(t, s, "11")
	})

	t.Run("int bounds must be whole numbers", func(t *testing.T) {
		s := ruleSchema("workers.count", domain.SettingInt, "min:0.0")
		wantRuleValid(t, s, "0", "0")
		wantRuleInvalid(t, s, "-1")

		sMalformed := ruleSchema("workers.count", domain.SettingInt, "min:1.5")
		wantRuleValid(t, sMalformed, "-100", "-100") // правило-подсказка игнорируется
	})

	t.Run("malformed min/max ignored", func(t *testing.T) {
		for _, rule := range []string{"min:", "min:abc", "max:", "max:NaN", "max:Inf"} {
			s := ruleSchema("workers.count", domain.SettingInt, rule)
			if err := Validate(s, "5"); err != nil {
				t.Errorf("rule %q: Validate(5) = %v, want nil (правило игнорируется)", rule, err)
			}
		}
	})

	t.Run("min/max on non-numeric type ignored", func(t *testing.T) {
		s := ruleSchema("mode", domain.SettingString, "min:5")
		wantRuleValid(t, s, "abc", "abc")
	})
}

func TestRuleHintsAndUnknownRules(t *testing.T) {
	t.Run("type hints json/duration/size do not add checks", func(t *testing.T) {
		// Для этих правил валидация уже выполнена по типу; они не ломают валидные значения.
		wantRuleValid(t, ruleSchema("cfg", domain.SettingInt, "json"), "42", "42")
		wantRuleValid(t, ruleSchema("cfg", domain.SettingString, "duration"), "not-a-duration", "not-a-duration")
		wantRuleValid(t, ruleSchema("cfg", domain.SettingString, "size"), "abc", "abc")
		wantRuleValid(t, ruleSchema("cfg", domain.SettingJSON, "json"), `{"a": 1}`, `{"a":1}`)
	})

	t.Run("unknown rule ignored", func(t *testing.T) {
		for _, rule := range []string{"uuid", "regex:^[a-z]+$", "must-be-blue", "oneofx:a,b"} {
			s := ruleSchema("mode", domain.SettingString, rule)
			if err := Validate(s, "ANYTHING"); err != nil {
				t.Errorf("rule %q: Validate = %v, want nil (неизвестное правило игнорируется)", rule, err)
			}
			// Тип при этом всё ещё проверяется.
			si := ruleSchema("count", domain.SettingInt, rule)
			if err := Validate(si, "not-int"); !errors.Is(err, ErrInvalid) {
				t.Errorf("rule %q: Validate(not-int) = %v, want ErrInvalid", rule, err)
			}
		}
	})

	t.Run("rule name is case-sensitive and trimmed", func(t *testing.T) {
		// С пробелами вокруг имени правило распознаётся.
		s := ruleSchema("log.level", domain.SettingString, "  oneof:info,warn  ")
		wantRuleValid(t, s, "info", "info")
		wantRuleInvalid(t, s, "debug")
		// Неизвестное имя в другом регистре — игнорируется.
		sUpper := ruleSchema("log.level", domain.SettingString, "OneOf:info,warn")
		wantRuleValid(t, sUpper, "debug", "debug")
	})

	t.Run("no validation means only type checks", func(t *testing.T) {
		s := ruleSchema("log.level", domain.SettingString, "")
		wantRuleValid(t, s, "anything", "anything")
	})
}

func TestRulesInValidateAll(t *testing.T) {
	schema := []domain.SettingSchema{
		{Key: "log.level", Type: domain.SettingString, Default: "info", Validation: "oneof:debug,info,warn,error"},
		{Key: "http.port", Type: domain.SettingInt, Default: "8080", Validation: "range:1024..65535"},
		{Key: "workers.count", Type: domain.SettingInt, Default: "4", Validation: "range:1..64"},
		{Key: "rate.limit.rps", Type: domain.SettingFloat, Default: "25.5", Validation: "min:0"},
		{Key: "risk.var.confidence", Type: domain.SettingFloat, Default: "0.99", Validation: "range:0..1"},
		{Key: "risk.max.position", Type: domain.SettingInt, Default: "1000000", Validation: "min:0"},
		{Key: "engine.mode", Type: domain.SettingString, Default: "prod", Validation: "oneof:prod,paper"},
		{Key: "http.timeout", Type: domain.SettingDuration, Default: "30s", Validation: "duration"},
		{Key: "cache.max_size", Type: domain.SettingSize, Default: "128Mi", Validation: "size"},
		{Key: "db.pool", Type: domain.SettingJSON, Default: `{"max_open":20}`, Validation: "json"},
		{Key: "custom.hint", Type: domain.SettingString, Default: "x", Validation: "some-unknown-rule"},
	}

	t.Run("defaults satisfy rules", func(t *testing.T) {
		if err := ValidateAll(schema, Defaults(schema)); err != nil {
			t.Fatalf("ValidateAll(Defaults) = %v, want nil", err)
		}
	})

	t.Run("valid override values", func(t *testing.T) {
		values := map[string]string{
			"log.level":           "debug",
			"http.port":           "1024",
			"workers.count":       "64",
			"rate.limit.rps":      "0",
			"risk.var.confidence": "1",
			"risk.max.position":   "0",
			"engine.mode":         "paper",
			"http.timeout":        "15s",
			"cache.max_size":      "256Mi",
			"db.pool":             `{"max_open":10}`,
			"custom.hint":         "anything",
		}
		if err := ValidateAll(schema, values); err != nil {
			t.Fatalf("ValidateAll(valid) = %v, want nil", err)
		}
	})

	invalidCases := []struct {
		name   string
		values map[string]string
		key    string
	}{
		{"oneof violation", map[string]string{"log.level": "verbose"}, "log.level"},
		{"engine mode violation", map[string]string{"engine.mode": "test"}, "engine.mode"},
		{"range below", map[string]string{"http.port": "80"}, "http.port"},
		{"range above", map[string]string{"http.port": "70000"}, "http.port"},
		{"range lower boundary off by one", map[string]string{"workers.count": "0"}, "workers.count"},
		{"range upper boundary off by one", map[string]string{"workers.count": "65"}, "workers.count"},
		{"min violation", map[string]string{"rate.limit.rps": "-0.5"}, "rate.limit.rps"},
		{"min violation int", map[string]string{"risk.max.position": "-1"}, "risk.max.position"},
		{"confidence above 1", map[string]string{"risk.var.confidence": "1.01"}, "risk.var.confidence"},
	}
	for _, c := range invalidCases {
		t.Run(c.name, func(t *testing.T) {
			err := ValidateAll(schema, c.values)
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("ValidateAll(%v) err = %v, want ErrInvalid", c.values, err)
			}
			if !strings.Contains(err.Error(), c.key) {
				t.Errorf("error %q does not mention key %q", err.Error(), c.key)
			}
		})
	}

	t.Run("deterministic: first rule violation in schema order", func(t *testing.T) {
		err := ValidateAll(schema, map[string]string{
			"http.port": "80",
			"log.level": "verbose",
		})
		if err == nil || !strings.Contains(err.Error(), "log.level") {
			t.Fatalf("ValidateAll(two invalid) err = %v, want mention of log.level", err)
		}
	})

	t.Run("Normalize rejects rule violations and returns canonical", func(t *testing.T) {
		s := schema[1] // http.port range:1024..65535
		if _, err := Normalize(s, "80"); !errors.Is(err, ErrInvalid) {
			t.Fatalf("Normalize(80) err = %v, want ErrInvalid", err)
		}
		norm, err := Normalize(s, "+2048")
		if err != nil || norm != "2048" {
			t.Fatalf("Normalize(+2048) = %q, %v, want 2048", norm, err)
		}
	})
}

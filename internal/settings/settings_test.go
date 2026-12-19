package settings

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"gamma-iaas/internal/domain"
)

func TestValidateAndNormalizeByType(t *testing.T) {
	type tc struct {
		name     string
		typ      domain.SettingType
		value    string
		valid    bool
		wantNorm string
	}

	cases := []tc{
		// --- string: любая непустая строка, без обрезки пробелов ---
		{"string/simple", domain.SettingString, "info", true, "info"},
		{"string/spaces inside", domain.SettingString, "hello world", true, "hello world"},
		{"string/spaces preserved", domain.SettingString, "  spaced  ", true, "  spaced  "},
		{"string/path", domain.SettingString, "/path/to/x", true, "/path/to/x"},
		{"string/empty", domain.SettingString, "", false, ""},

		// --- int: strconv.Atoi, каноническая запись через strconv.Itoa ---
		{"int/zero", domain.SettingInt, "0", true, "0"},
		{"int/positive", domain.SettingInt, "42", true, "42"},
		{"int/negative", domain.SettingInt, "-7", true, "-7"},
		{"int/plus sign", domain.SettingInt, "+5", true, "5"},
		{"int/leading zeros", domain.SettingInt, "007", true, "7"},
		{"int/negative zero", domain.SettingInt, "-0", true, "0"},
		{"int/empty", domain.SettingInt, "", false, ""},
		{"int/fraction", domain.SettingInt, "1.5", false, ""},
		{"int/text", domain.SettingInt, "abc", false, ""},
		{"int/leading space", domain.SettingInt, " 5", false, ""},
		{"int/trailing space", domain.SettingInt, "5 ", false, ""},
		{"int/underscore", domain.SettingInt, "1_000", false, ""},
		{"int/overflow", domain.SettingInt, "99999999999999999999", false, ""},

		// --- float: strconv.ParseFloat, только конечные числа ---
		{"float/zero", domain.SettingFloat, "0", true, "0"},
		{"float/simple", domain.SettingFloat, "25.5", true, "25.5"},
		{"float/negative", domain.SettingFloat, "-0.5", true, "-0.5"},
		{"float/exponent", domain.SettingFloat, "1e3", true, "1000"},
		{"float/small", domain.SettingFloat, "0.015", true, "0.015"},
		{"float/integer-like", domain.SettingFloat, "1", true, "1"},
		{"float/trailing zeros", domain.SettingFloat, "25.50", true, "25.5"},
		{"float/empty", domain.SettingFloat, "", false, ""},
		{"float/text", domain.SettingFloat, "abc", false, ""},
		{"float/comma", domain.SettingFloat, "1,5", false, ""},
		{"float/two dots", domain.SettingFloat, "1.2.3", false, ""},
		{"float/leading space", domain.SettingFloat, " 1.5", false, ""},
		{"float/NaN", domain.SettingFloat, "NaN", false, ""},
		{"float/Inf", domain.SettingFloat, "Inf", false, ""},
		{"float/plus Inf", domain.SettingFloat, "+Inf", false, ""},
		{"float/minus Inf", domain.SettingFloat, "-Inf", false, ""},
		{"float/Infinity", domain.SettingFloat, "Infinity", false, ""},

		// --- bool: строго "true" / "false" ---
		{"bool/true", domain.SettingBool, "true", true, "true"},
		{"bool/false", domain.SettingBool, "false", true, "false"},
		{"bool/empty", domain.SettingBool, "", false, ""},
		{"bool/upper", domain.SettingBool, "TRUE", false, ""},
		{"bool/title", domain.SettingBool, "True", false, ""},
		{"bool/one", domain.SettingBool, "1", false, ""},
		{"bool/zero", domain.SettingBool, "0", false, ""},
		{"bool/yes", domain.SettingBool, "yes", false, ""},
		{"bool/leading space", domain.SettingBool, " true", false, ""},
		{"bool/trailing space", domain.SettingBool, "false ", false, ""},

		// --- json: json.Valid + компактная каноническая запись ---
		{"json/object compact", domain.SettingJSON, `{"max_open":20,"max_idle":5}`, true, `{"max_open":20,"max_idle":5}`},
		{"json/object with spaces", domain.SettingJSON, `{"a": 1, "b": [1, 2]}`, true, `{"a":1,"b":[1,2]}`},
		{"json/outer spaces", domain.SettingJSON, `  { "a" : 1 }  `, true, `{"a":1}`},
		{"json/array", domain.SettingJSON, `[1, 2, 3]`, true, `[1,2,3]`},
		{"json/string", domain.SettingJSON, `"text"`, true, `"text"`},
		{"json/number", domain.SettingJSON, `123`, true, `123`},
		{"json/true", domain.SettingJSON, `true`, true, `true`},
		{"json/null", domain.SettingJSON, `null`, true, `null`},
		{"json/empty", domain.SettingJSON, "", false, ""},
		{"json/open brace", domain.SettingJSON, `{`, false, ""},
		{"json/missing value", domain.SettingJSON, `{"a":}`, false, ""},
		{"json/trailing garbage", domain.SettingJSON, `{"a":1} extra`, false, ""},
		{"json/single quotes", domain.SettingJSON, `{'a':1}`, false, ""},
		{"json/trailing comma", domain.SettingJSON, `[1,2,]`, false, ""},

		// --- duration: time.ParseDuration + каноническая запись time.Duration.String ---
		{"duration/seconds", domain.SettingDuration, "30s", true, "30s"},
		{"duration/compound", domain.SettingDuration, "1m30s", true, "1m30s"},
		{"duration/seconds to minutes", domain.SettingDuration, "90s", true, "1m30s"},
		{"duration/millis", domain.SettingDuration, "200ms", true, "200ms"},
		{"duration/seconds to minutes canonical", domain.SettingDuration, "60s", true, "1m0s"},
		{"duration/hours", domain.SettingDuration, "1h", true, "1h0m0s"},
		{"duration/zero bare", domain.SettingDuration, "0", true, "0s"},
		{"duration/zero", domain.SettingDuration, "0s", true, "0s"},
		{"duration/negative", domain.SettingDuration, "-5s", true, "-5s"},
		{"duration/empty", domain.SettingDuration, "", false, ""},
		{"duration/no unit", domain.SettingDuration, "30", false, ""},
		{"duration/days unsupported", domain.SettingDuration, "5d", false, ""},
		{"duration/text", domain.SettingDuration, "abc", false, ""},
		{"duration/space inside", domain.SettingDuration, "1m 30s", false, ""},
		{"duration/leading space", domain.SettingDuration, " 30s", false, ""},
		{"duration/trailing space", domain.SettingDuration, "30s ", false, ""},

		// --- size: ^\d+(Ki|Mi|Gi|Ti|K|M|G|T|B)?$, без интерпретации единиц ---
		{"size/Mi", domain.SettingSize, "128Mi", true, "128Mi"},
		{"size/Gi", domain.SettingSize, "1Gi", true, "1Gi"},
		{"size/Ki", domain.SettingSize, "512Ki", true, "512Ki"},
		{"size/Ti", domain.SettingSize, "2Ti", true, "2Ti"},
		{"size/B", domain.SettingSize, "10B", true, "10B"},
		{"size/K", domain.SettingSize, "10K", true, "10K"},
		{"size/M", domain.SettingSize, "10M", true, "10M"},
		{"size/G", domain.SettingSize, "10G", true, "10G"},
		{"size/T", domain.SettingSize, "10T", true, "10T"},
		{"size/bare number", domain.SettingSize, "1024", true, "1024"},
		{"size/zero", domain.SettingSize, "0", true, "0"},
		{"size/leading zeros", domain.SettingSize, "007Mi", true, "007Mi"},
		{"size/empty", domain.SettingSize, "", false, ""},
		{"size/no number", domain.SettingSize, "Mi", false, ""},
		{"size/fraction", domain.SettingSize, "1.5Gi", false, ""},
		{"size/lowercase suffix", domain.SettingSize, "128mb", false, ""},
		{"size/MB not allowed", domain.SettingSize, "128MB", false, ""},
		{"size/ki lowercase", domain.SettingSize, "128ki", false, ""},
		{"size/MiB not allowed", domain.SettingSize, "128MiB", false, ""},
		{"size/space between", domain.SettingSize, "128 Mi", false, ""},
		{"size/negative", domain.SettingSize, "-1Gi", false, ""},
		{"size/exponent", domain.SettingSize, "1e3", false, ""},
		{"size/trailing space", domain.SettingSize, "128Mi ", false, ""},
		{"size/leading space", domain.SettingSize, " 128Mi", false, ""},
		{"size/no unit suffix iB", domain.SettingSize, "128KiB", false, ""},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := domain.SettingSchema{Key: "test.key", Type: c.typ}
			err := Validate(s, c.value)
			norm, nerr := Normalize(s, c.value)
			if c.valid {
				if err != nil {
					t.Fatalf("Validate(%q, %q) = %v, want nil", c.typ, c.value, err)
				}
				if nerr != nil {
					t.Fatalf("Normalize(%q, %q) = %v, want nil", c.typ, c.value, nerr)
				}
				if norm != c.wantNorm {
					t.Fatalf("Normalize(%q, %q) = %q, want %q", c.typ, c.value, norm, c.wantNorm)
				}
				// Нормализованное значение снова валидно.
				if err := Validate(s, norm); err != nil {
					t.Fatalf("Validate(normalized %q) = %v, want nil", norm, err)
				}
			} else {
				if err == nil {
					t.Fatalf("Validate(%q, %q) = nil, want error", c.typ, c.value)
				}
				if !errors.Is(err, ErrInvalid) {
					t.Fatalf("Validate(%q, %q) err = %v, want wrapping ErrInvalid", c.typ, c.value, err)
				}
				if nerr == nil {
					t.Fatalf("Normalize(%q, %q) = %q, nil, want error", c.typ, c.value, norm)
				}
				if !errors.Is(nerr, ErrInvalid) {
					t.Fatalf("Normalize(%q, %q) err = %v, want wrapping ErrInvalid", c.typ, c.value, nerr)
				}
				if norm != "" {
					t.Fatalf("Normalize(%q, %q) on error = %q, want empty string", c.typ, c.value, norm)
				}
			}
		})
	}
}

func TestUnknownSettingType(t *testing.T) {
	for _, typ := range []domain.SettingType{"", "uuid", "text", "STRING", "number"} {
		s := domain.SettingSchema{Key: "some.key", Type: typ}
		if err := Validate(s, "value"); !errors.Is(err, ErrUnknownType) {
			t.Errorf("Validate(type=%q) err = %v, want ErrUnknownType", typ, err)
		}
		if _, err := Normalize(s, "value"); !errors.Is(err, ErrUnknownType) {
			t.Errorf("Normalize(type=%q) err = %v, want ErrUnknownType", typ, err)
		}
	}
}

func TestValidateErrorMentionsKey(t *testing.T) {
	s := domain.SettingSchema{Key: "http.port", Type: domain.SettingInt, Description: "Порт"}
	err := Validate(s, "not-a-number")
	if err == nil {
		t.Fatal("Validate: want error")
	}
	if !strings.Contains(err.Error(), "http.port") {
		t.Errorf("error %q does not mention key http.port", err.Error())
	}
	err = Validate(domain.SettingSchema{Key: "weird.key", Type: "bogus"}, "x")
	if err == nil || !strings.Contains(err.Error(), "weird.key") || !strings.Contains(err.Error(), "bogus") {
		t.Errorf("unknown type error = %v, want mention of key and type", err)
	}
}

func TestDefaults(t *testing.T) {
	schema := []domain.SettingSchema{
		{Key: "log.level", Type: domain.SettingString, Default: "info"},
		{Key: "http.port", Type: domain.SettingInt, Default: "8080"},
		{Key: "db.pool", Type: domain.SettingJSON, Default: `{"max_open":20}`},
		{Key: "empty.default", Type: domain.SettingString, Default: ""},
	}
	got := Defaults(schema)
	want := map[string]string{
		"log.level":     "info",
		"http.port":     "8080",
		"db.pool":       `{"max_open":20}`,
		"empty.default": "",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Defaults = %#v, want %#v", got, want)
	}
	// Возвращается новая map: мутация не влияет на следующие вызовы.
	got["http.port"] = "9999"
	if again := Defaults(schema); again["http.port"] != "8080" {
		t.Fatalf("Defaults returned shared map: %#v", again)
	}
	// Пустая/отсутствующая схема → пустая не-nil map.
	if empty := Defaults(nil); empty == nil || len(empty) != 0 {
		t.Fatalf("Defaults(nil) = %#v, want empty non-nil map", empty)
	}
	if empty := Defaults([]domain.SettingSchema{}); empty == nil || len(empty) != 0 {
		t.Fatalf("Defaults(empty) = %#v, want empty non-nil map", empty)
	}
}

func TestValidateAll(t *testing.T) {
	schema := []domain.SettingSchema{
		{Key: "log.level", Type: domain.SettingString, Default: "info"},
		{Key: "http.port", Type: domain.SettingInt, Default: "8080"},
		{Key: "http.timeout", Type: domain.SettingDuration, Default: "30s"},
		{Key: "db.pool", Type: domain.SettingJSON, Default: `{"max_open":20,"max_idle":5}`},
		{Key: "cache.max_size", Type: domain.SettingSize, Default: "128Mi"},
		{Key: "rate.limit.rps", Type: domain.SettingFloat, Default: "25.5"},
		{Key: "kafka.consumer.enabled", Type: domain.SettingBool, Default: "true"},
	}

	t.Run("nil and empty values are fine", func(t *testing.T) {
		if err := ValidateAll(schema, nil); err != nil {
			t.Fatalf("ValidateAll(nil) = %v", err)
		}
		if err := ValidateAll(schema, map[string]string{}); err != nil {
			t.Fatalf("ValidateAll(empty) = %v", err)
		}
	})

	t.Run("defaults are valid", func(t *testing.T) {
		if err := ValidateAll(schema, Defaults(schema)); err != nil {
			t.Fatalf("ValidateAll(Defaults) = %v, want nil", err)
		}
	})

	t.Run("partial values allowed (missing keys fall back to defaults)", func(t *testing.T) {
		if err := ValidateAll(schema, map[string]string{"http.port": "9090"}); err != nil {
			t.Fatalf("ValidateAll(partial) = %v, want nil", err)
		}
	})

	t.Run("all valid values", func(t *testing.T) {
		values := map[string]string{
			"log.level":              "warn",
			"http.port":              "9090",
			"http.timeout":           "15s",
			"db.pool":                `{"max_open":10,"max_idle":2}`,
			"cache.max_size":         "256Mi",
			"rate.limit.rps":         "100.5",
			"kafka.consumer.enabled": "false",
		}
		if err := ValidateAll(schema, values); err != nil {
			t.Fatalf("ValidateAll(valid) = %v, want nil", err)
		}
		// Значения из Defaults тоже должны приниматься.
	})

	t.Run("invalid value reports key", func(t *testing.T) {
		err := ValidateAll(schema, map[string]string{"http.port": "abc"})
		if !errors.Is(err, ErrInvalid) {
			t.Fatalf("ValidateAll(invalid) err = %v, want ErrInvalid", err)
		}
		if !strings.Contains(err.Error(), "http.port") {
			t.Errorf("error %q does not mention http.port", err.Error())
		}
	})

	for _, c := range []struct {
		name   string
		values map[string]string
		key    string
	}{
		{"invalid duration", map[string]string{"http.timeout": "5d"}, "http.timeout"},
		{"invalid json", map[string]string{"db.pool": `{oops`}, "db.pool"},
		{"invalid size", map[string]string{"cache.max_size": "1.5Gi"}, "cache.max_size"},
		{"invalid float", map[string]string{"rate.limit.rps": "NaN"}, "rate.limit.rps"},
		{"invalid bool", map[string]string{"kafka.consumer.enabled": "1"}, "kafka.consumer.enabled"},
		{"empty string", map[string]string{"log.level": ""}, "log.level"},
	} {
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

	t.Run("unknown key rejected", func(t *testing.T) {
		err := ValidateAll(schema, map[string]string{"http.port": "8080", "no.such.key": "1"})
		if !errors.Is(err, ErrInvalid) {
			t.Fatalf("ValidateAll(unknown key) err = %v, want ErrInvalid", err)
		}
		if !strings.Contains(err.Error(), "no.such.key") {
			t.Errorf("error %q does not mention unknown key", err.Error())
		}
	})

	t.Run("deterministic: first invalid key in schema order", func(t *testing.T) {
		// log.level в схеме раньше http.port — о нём и должна быть ошибка.
		err := ValidateAll(schema, map[string]string{
			"http.port": "abc",
			"log.level": "",
		})
		if err == nil || !strings.Contains(err.Error(), "log.level") {
			t.Fatalf("ValidateAll(multiple invalid) err = %v, want mention of log.level", err)
		}
	})

	t.Run("schema with unknown type rejected", func(t *testing.T) {
		bad := []domain.SettingSchema{{Key: "weird", Type: "blob"}}
		if err := ValidateAll(bad, map[string]string{"weird": "x"}); !errors.Is(err, ErrUnknownType) {
			t.Fatalf("ValidateAll(unknown type) err = %v, want ErrUnknownType", err)
		}
	})
}

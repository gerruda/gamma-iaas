package config

import (
	"reflect"
	"testing"
)

// clearEnv сбрасывает все переменные окружения, которые читает Load(),
// чтобы тесты не зависели от окружения запуска.
func clearEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"APP_MODE", "HTTP_ADDR", "GRPC_ADDR", "DATABASE_URL", "ETCD_ENDPOINTS", "REDIS_ADDR",
		"LLM_PROVIDER", "QWEN_BASE_URL", "QWEN_API_KEY", "QWEN_MODEL", "ANSIBLE_PLAYBOOK", "AUTO_SEED",
	} {
		t.Setenv(k, "")
	}
}

func TestLoadDefaults(t *testing.T) {
	clearEnv(t)
	cfg := Load()

	want := Config{
		Mode:            "memory",
		HTTPAddr:        ":8080",
		GRPCAddr:        ":50051",
		DatabaseURL:     "",
		EtcdEndpoints:   nil,
		RedisAddr:       "",
		LLMProvider:     "stub",
		QwenBaseURL:     "https://dashscope.aliyuncs.com/compatible-mode/v1",
		QwenAPIKey:      "",
		QwenModel:       "qwen-flash",
		AnsiblePlaybook: "ansible/bootstrap.yml",
		AutoSeed:        true,
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Fatalf("Load() с пустым env:\n got %+v\nwant %+v", cfg, want)
	}
}

func TestLoadFromEnv(t *testing.T) {
	clearEnv(t)
	t.Setenv("APP_MODE", "prod")
	t.Setenv("HTTP_ADDR", ":9090")
	t.Setenv("GRPC_ADDR", ":50052")
	t.Setenv("DATABASE_URL", "postgres://user:pass@localhost:5432/gamma?sslmode=disable")
	t.Setenv("ETCD_ENDPOINTS", " http://127.0.0.1:2379 , http://127.0.0.1:2380 ,, ")
	t.Setenv("REDIS_ADDR", "127.0.0.1:6379")
	t.Setenv("LLM_PROVIDER", "qwen")
	t.Setenv("QWEN_BASE_URL", "http://qwen.local/v1")
	t.Setenv("QWEN_API_KEY", "secret-key")
	t.Setenv("QWEN_MODEL", "qwen-max")
	t.Setenv("ANSIBLE_PLAYBOOK", "custom/bootstrap.yml")
	t.Setenv("AUTO_SEED", "false")

	cfg := Load()
	if cfg.Mode != "prod" {
		t.Errorf("Mode = %q, want prod", cfg.Mode)
	}
	if cfg.HTTPAddr != ":9090" || cfg.GRPCAddr != ":50052" {
		t.Errorf("адреса = %q / %q", cfg.HTTPAddr, cfg.GRPCAddr)
	}
	if cfg.DatabaseURL != "postgres://user:pass@localhost:5432/gamma?sslmode=disable" {
		t.Errorf("DatabaseURL = %q", cfg.DatabaseURL)
	}
	wantEndpoints := []string{"http://127.0.0.1:2379", "http://127.0.0.1:2380"}
	if !reflect.DeepEqual(cfg.EtcdEndpoints, wantEndpoints) {
		t.Errorf("EtcdEndpoints = %#v, want %#v", cfg.EtcdEndpoints, wantEndpoints)
	}
	if cfg.RedisAddr != "127.0.0.1:6379" {
		t.Errorf("RedisAddr = %q", cfg.RedisAddr)
	}
	if cfg.LLMProvider != "qwen" || cfg.QwenBaseURL != "http://qwen.local/v1" || cfg.QwenAPIKey != "secret-key" || cfg.QwenModel != "qwen-max" {
		t.Errorf("LLM-настройки = %q / %q / %q / %q", cfg.LLMProvider, cfg.QwenBaseURL, cfg.QwenAPIKey, cfg.QwenModel)
	}
	if cfg.AnsiblePlaybook != "custom/bootstrap.yml" {
		t.Errorf("AnsiblePlaybook = %q", cfg.AnsiblePlaybook)
	}
	if cfg.AutoSeed != false {
		t.Errorf("AutoSeed = %v, want false", cfg.AutoSeed)
	}
}

// TestLoadAutoSeedVariants проверяет разбор булевой переменной AUTO_SEED:
// 1/true/yes/on → true; 0/false/no/off → false (без учёта регистра и пробелов);
// неизвестное значение → дефолт true.
func TestLoadAutoSeedVariants(t *testing.T) {
	cases := []struct {
		val  string
		want bool
	}{
		{"1", true},
		{"true", true},
		{"TRUE", true},
		{"yes", true},
		{"on", true},
		{" true ", true},
		{"0", false},
		{"false", false},
		{"FALSE", false},
		{"no", false},
		{"off", false},
		{" false ", false},
		{"maybe", true}, // неизвестное значение → дефолт
		{"2", true},
	}
	for _, c := range cases {
		t.Run(c.val, func(t *testing.T) {
			clearEnv(t)
			t.Setenv("AUTO_SEED", c.val)
			if got := Load().AutoSeed; got != c.want {
				t.Fatalf("AUTO_SEED=%q: AutoSeed = %v, want %v", c.val, got, c.want)
			}
		})
	}
}

func TestGetenvHelpers(t *testing.T) {
	t.Run("getenv", func(t *testing.T) {
		t.Setenv("GAMMA_TEST_EMPTY", "")
		if got := getenv("GAMMA_TEST_EMPTY", "fallback"); got != "fallback" {
			t.Errorf("getenv(empty) = %q, want fallback", got)
		}
		t.Setenv("GAMMA_TEST_SET", "value")
		if got := getenv("GAMMA_TEST_SET", "fallback"); got != "value" {
			t.Errorf("getenv(set) = %q, want value", got)
		}
	})

	t.Run("getenvBool", func(t *testing.T) {
		cases := []struct {
			val       string
			def, want bool
		}{
			{"", true, true},
			{"", false, false},
			{"1", false, true},
			{"true", false, true},
			{"yes", false, true},
			{"on", false, true},
			{"0", true, false},
			{"false", true, false},
			{"no", true, false},
			{"off", true, false},
			{"maybe", true, true},
			{"maybe", false, false},
			{"2", false, false},
		}
		for _, c := range cases {
			t.Setenv("GAMMA_TEST_BOOL", c.val)
			if got := getenvBool("GAMMA_TEST_BOOL", c.def); got != c.want {
				t.Errorf("getenvBool(%q, def=%v) = %v, want %v", c.val, c.def, got, c.want)
			}
		}
	})
}

func TestSplitNonEmpty(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want []string
	}{
		{"empty", "", nil},
		{"spaces only", "   \t ", nil},
		{"single", "a", []string{"a"}},
		{"two", "a,b", []string{"a", "b"}},
		{"spaces and empty parts", " a , b ,, ", []string{"a", "b"}},
		{"only separators", ",,", []string{}},
		{"only comma", ",", []string{}},
		{"urls", "http://a:2379,http://b:2380", []string{"http://a:2379", "http://b:2380"}},
		{"trailing comma", "http://a:2379,", []string{"http://a:2379"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := splitNonEmpty(c.in)
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("splitNonEmpty(%q) = %#v, want %#v", c.in, got, c.want)
			}
		})
	}
}

// TestSplitNonEmptyEmptyInputsAreNil — пустой/пробельный ETCD_ENDPOINTS даёт nil
// (а не пустой слайс), чтобы конфиг с пустым env совпадал с дефолтом.
func TestSplitNonEmptyEmptyInputsAreNil(t *testing.T) {
	clearEnv(t)
	if cfg := Load(); cfg.EtcdEndpoints != nil {
		t.Fatalf("EtcdEndpoints = %#v, want nil при пустом ETCD_ENDPOINTS", cfg.EtcdEndpoints)
	}
	t.Setenv("ETCD_ENDPOINTS", "   ")
	if cfg := Load(); cfg.EtcdEndpoints != nil {
		t.Fatalf("EtcdEndpoints = %#v, want nil при пробельном ETCD_ENDPOINTS", cfg.EtcdEndpoints)
	}
	t.Setenv("ETCD_ENDPOINTS", "http://one:2379")
	if cfg := Load(); !reflect.DeepEqual(cfg.EtcdEndpoints, []string{"http://one:2379"}) {
		t.Fatalf("EtcdEndpoints = %#v", cfg.EtcdEndpoints)
	}
}

// Package settings валидирует и нормализует типизированные настройки сервисов,
// описанные схемой domain.SettingSchema (PLAN.md §20).
//
// Значения хранятся в etcd строками; тип и правила проверки берутся из схемы.
package settings

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"gamma-iaas/internal/domain"
)

var (
	// ErrInvalid — значение не соответствует типу настройки или ключ не описан в схеме.
	ErrInvalid = errors.New("invalid setting value")
	// ErrUnknownType — тип настройки не поддерживается.
	ErrUnknownType = errors.New("unknown setting type")
)

// sizeRe — допустимый размер: целое число и необязательный суффикс
// Ki/Mi/Gi/Ti/K/M/G/T/B. Единицы не интерпретируются (128Mi хранится как есть).
var sizeRe = regexp.MustCompile(`^\d+(Ki|Mi|Gi|Ti|K|M|G|T|B)?$`)

// keyName — человекочитаемое имя настройки для текста ошибки.
func keyName(s domain.SettingSchema) string {
	if s.Key == "" {
		return "настройка"
	}
	return fmt.Sprintf("настройка %q", s.Key)
}

// Validate проверяет значение value на соответствие типу схемы s и правилам
// поля SettingSchema.Validation (oneof / range / min / max — см. validateRules).
// Правила применяются к нормализованному значению (Normalize), поэтому,
// например, "+5" для int проходит oneof:5, а "1.0" для float — oneof:1.
//
// Правила по типам:
//   - string   — любая непустая строка; пробелы не обрезаются (пустое значение недопустимо);
//   - int      — strconv.Atoi (знаковое целое в диапазоне int);
//   - float    — strconv.ParseFloat(…, 64), только конечные числа (NaN/±Inf отклоняются);
//   - bool     — строго "true" или "false" (TRUE, 1, yes и пробелы — ошибка);
//   - json     — json.Valid (строгий JSON: без комментариев, висячих запятых, одинарных кавычек);
//   - duration — time.ParseDuration ("30s", "1m30s", "200ms"; отрицательные допустимы);
//   - size     — ^\d+(Ki|Mi|Gi|Ti|K|M|G|T|B)?$ (единицы не интерпретируются);
//   - неизвестный или пустой тип — ErrUnknownType.
//
// Ошибки оборачивают ErrInvalid (или ErrUnknownType) и содержат ключ настройки.
func Validate(s domain.SettingSchema, value string) error {
	if err := validateType(s, value); err != nil {
		return err
	}
	norm, err := normalizeValue(s, value)
	if err != nil {
		return err
	}
	return validateRules(s, norm)
}

// validateType проверяет только соответствие значения типу (без правил Validation).
func validateType(s domain.SettingSchema, value string) error {
	switch s.Type {
	case domain.SettingString:
		if value == "" {
			return fmt.Errorf("%w: %s: пустое значение для типа string", ErrInvalid, keyName(s))
		}
		return nil
	case domain.SettingInt:
		if _, err := strconv.Atoi(value); err != nil {
			return fmt.Errorf("%w: %s: %q не является целым числом", ErrInvalid, keyName(s), value)
		}
		return nil
	case domain.SettingFloat:
		f, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return fmt.Errorf("%w: %s: %q не является числом", ErrInvalid, keyName(s), value)
		}
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return fmt.Errorf("%w: %s: %q должно быть конечным числом", ErrInvalid, keyName(s), value)
		}
		return nil
	case domain.SettingBool:
		if value != "true" && value != "false" {
			return fmt.Errorf("%w: %s: %q не является bool (допустимо строго \"true\" или \"false\")", ErrInvalid, keyName(s), value)
		}
		return nil
	case domain.SettingJSON:
		if !json.Valid([]byte(value)) {
			return fmt.Errorf("%w: %s: значение не является корректным JSON", ErrInvalid, keyName(s))
		}
		return nil
	case domain.SettingDuration:
		if _, err := time.ParseDuration(value); err != nil {
			return fmt.Errorf("%w: %s: %q не является длительностью (примеры: 30s, 1m30s, 200ms)", ErrInvalid, keyName(s), value)
		}
		return nil
	case domain.SettingSize:
		if !sizeRe.MatchString(value) {
			return fmt.Errorf("%w: %s: %q не является размером (примеры: 128Mi, 1Gi, 10G, 512B)", ErrInvalid, keyName(s), value)
		}
		return nil
	default:
		return fmt.Errorf("%w: %s: тип %q", ErrUnknownType, keyName(s), s.Type)
	}
}

// Normalize проверяет значение (тип и правила Validation) и приводит его
// к канонической строке для хранения:
//   - int      — strconv.Itoa ("+5" → "5", "007" → "7", "-0" → "0");
//   - float    — strconv.FormatFloat(f, 'g', -1, 64) ("25.50" → "25.5", "1e3" → "1000");
//   - duration — time.Duration.String() ("90s" → "1m30s", "0" → "0s", "1h" → "1h0m0s");
//   - json     — компактная запись без незначащих пробелов;
//   - string, bool, size — без изменений (после проверки).
//
// При ошибке возвращает пустую строку и ошибку Validate (ErrInvalid/ErrUnknownType).
func Normalize(s domain.SettingSchema, value string) (string, error) {
	if err := validateType(s, value); err != nil {
		return "", err
	}
	norm, err := normalizeValue(s, value)
	if err != nil {
		return "", err
	}
	if err := validateRules(s, norm); err != nil {
		return "", err
	}
	return norm, nil
}

// normalizeValue приводит уже проверенное по типу значение к канонической
// строке (без проверки правил Validation).
func normalizeValue(s domain.SettingSchema, value string) (string, error) {
	switch s.Type {
	case domain.SettingInt:
		n, err := strconv.Atoi(value)
		if err != nil { // недостижимо после Validate, оставлено для безопасности
			return "", fmt.Errorf("%w: %s: %q не является целым числом", ErrInvalid, keyName(s), value)
		}
		return strconv.Itoa(n), nil
	case domain.SettingFloat:
		f, err := strconv.ParseFloat(value, 64)
		if err != nil { // недостижимо после Validate
			return "", fmt.Errorf("%w: %s: %q не является числом", ErrInvalid, keyName(s), value)
		}
		return strconv.FormatFloat(f, 'g', -1, 64), nil
	case domain.SettingDuration:
		d, err := time.ParseDuration(value)
		if err != nil { // недостижимо после Validate
			return "", fmt.Errorf("%w: %s: %q не является длительностью", ErrInvalid, keyName(s), value)
		}
		return d.String(), nil
	case domain.SettingJSON:
		var buf bytes.Buffer
		if err := json.Compact(&buf, []byte(value)); err != nil {
			return "", fmt.Errorf("%w: %s: значение не является корректным JSON", ErrInvalid, keyName(s))
		}
		return buf.String(), nil
	default:
		return value, nil
	}
}

// validateRules применяет правила поля SettingSchema.Validation к нормализованному
// значению norm.
//
// Формат: правила разделяются ";", каждое — "<имя>" или "<имя>:<аргумент>"
// (в seed-схемах на ключ приходится по одному правилу).
// Поддерживаются:
//   - oneof:v1,v2,... — norm должен совпасть с одним из значений списка;
//     элементы списка сравниваются в канонической форме для типа настройки
//     (oneof:1.0,2.5 для float эквивалентно oneof:1,2.5);
//   - range:<from>..<to> — для int/float, границы включительно; границы
//     парсятся как float64, для int обе границы обязаны быть целыми;
//   - min:<N> / max:<N> — для int/float, граница включительно; для int N целое;
//   - json, duration, size — подсказки типа (валидация уже выполнена по типу),
//     дополнительных проверок не добавляют;
//   - неизвестные правила, правила с пустым/некорректным аргументом, а также
//     range/min/max для нечисловых типов — игнорируются: Validation — подсказка,
//     опечатка в ней не должна ломать настройку.
//
// Имена правил чувствительны к регистру; пробелы вокруг имени, аргумента и
// элементов списка oneof отбрасываются. Ошибки оборачивают ErrInvalid и
// содержат ключ настройки и понятное описание нарушения.
func validateRules(s domain.SettingSchema, norm string) error {
	if strings.TrimSpace(s.Validation) == "" {
		return nil
	}
	numeric := s.Type == domain.SettingInt || s.Type == domain.SettingFloat
	var num float64
	if numeric {
		var err error
		num, err = strconv.ParseFloat(norm, 64)
		if err != nil {
			// Недостижимо после validateType; правило не должно маскировать тип.
			return nil
		}
	}
	for _, raw := range strings.Split(s.Validation, ";") {
		rule := strings.TrimSpace(raw)
		if rule == "" {
			continue
		}
		name, arg, hasArg := strings.Cut(rule, ":")
		name = strings.TrimSpace(name)
		arg = strings.TrimSpace(arg)
		switch name {
		case "oneof":
			if !hasArg || arg == "" {
				continue // некорректное правило — игнорируем
			}
			if !oneOfMatch(s, norm, arg) {
				return fmt.Errorf("%w: %s: значение %q не входит в список допустимых (oneof: %s)", ErrInvalid, keyName(s), norm, arg)
			}
		case "range":
			if !numeric || !hasArg {
				continue
			}
			from, to, ok := parseRangeRule(s.Type, arg)
			if !ok {
				continue
			}
			if num < from || num > to {
				return fmt.Errorf("%w: %s: значение %s вне диапазона [%s..%s]", ErrInvalid, keyName(s), norm, formatBound(from), formatBound(to))
			}
		case "min":
			if !numeric || !hasArg {
				continue
			}
			bound, ok := parseBoundRule(s.Type, arg)
			if !ok {
				continue
			}
			if num < bound {
				return fmt.Errorf("%w: %s: значение %s меньше минимума %s", ErrInvalid, keyName(s), norm, formatBound(bound))
			}
		case "max":
			if !numeric || !hasArg {
				continue
			}
			bound, ok := parseBoundRule(s.Type, arg)
			if !ok {
				continue
			}
			if num > bound {
				return fmt.Errorf("%w: %s: значение %s больше максимума %s", ErrInvalid, keyName(s), norm, formatBound(bound))
			}
		case "json", "duration", "size":
			// подсказка типа — проверка уже выполнена по типу
		default:
			// неизвестное правило — игнорируем
		}
	}
	return nil
}

// oneOfMatch проверяет, входит ли нормализованное значение norm в список oneof.
// Элементы списка сравниваются как есть и в канонической форме для типа настройки.
func oneOfMatch(s domain.SettingSchema, norm, arg string) bool {
	for _, item := range strings.Split(arg, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if item == norm {
			return true
		}
		if normItem, err := normalizeValue(s, item); err == nil && normItem == norm {
			return true
		}
	}
	return false
}

// parseRangeRule разбирает аргумент "from..to". Для int границы обязаны быть
// целыми; from > to считается некорректным правилом.
func parseRangeRule(typ domain.SettingType, arg string) (from, to float64, ok bool) {
	parts := strings.Split(arg, "..")
	if len(parts) != 2 {
		return 0, 0, false
	}
	from, okFrom := parseBoundRule(typ, parts[0])
	to, okTo := parseBoundRule(typ, parts[1])
	if !okFrom || !okTo || from > to {
		return 0, 0, false
	}
	return from, to, true
}

// parseBoundRule парсит числовую границу min/max/range; для int требует, чтобы
// значение границы было целым (запись вида "1.0" допустима, "1.5" — нет).
func parseBoundRule(typ domain.SettingType, raw string) (float64, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, false
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	if typ == domain.SettingInt && math.Trunc(v) != v {
		return 0, false
	}
	return v, true
}

// formatBound — компактная запись числовой границы для текста ошибки.
func formatBound(v float64) string {
	return strconv.FormatFloat(v, 'g', -1, 64)
}

// Defaults возвращает значения по умолчанию из схемы (новая map на каждый вызов).
func Defaults(schema []domain.SettingSchema) map[string]string {
	out := make(map[string]string, len(schema))
	for _, s := range schema {
		out[s.Key] = s.Default
	}
	return out
}

// ValidateAll проверяет набор значений по схеме:
//   - значения для ключей схемы проверяются через Validate;
//   - ключи, отсутствующие в values, допустимы (для них действуют Defaults);
//   - ключи из values, не описанные в схеме, отклоняются (ErrInvalid).
//
// Ошибка детерминирована: значения проверяются в порядке схемы, затем
// неизвестные ключи — в лексикографическом порядке.
func ValidateAll(schema []domain.SettingSchema, values map[string]string) error {
	known := make(map[string]struct{}, len(schema))
	for _, s := range schema {
		known[s.Key] = struct{}{}
		if v, ok := values[s.Key]; ok {
			if err := Validate(s, v); err != nil {
				return err
			}
		}
	}
	var unknown []string
	for k := range values {
		if _, ok := known[k]; !ok {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		slices.Sort(unknown)
		return fmt.Errorf("%w: ключ %q не описан в схеме настроек", ErrInvalid, unknown[0])
	}
	return nil
}

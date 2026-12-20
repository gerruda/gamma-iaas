#!/usr/bin/env bash
# Live-тесты ИИ-помощника против реальной Qwen (internal/agent/live_qwen_test.go).
#
# Гейт по QWEN_API_KEY: без ключа live-тесты SKIP-аются, скрипт завершается с
# кодом 2 и подсказкой. Ключ читается из окружения или из .env (gitignored);
# значения переменных никогда не печатаются.
#
# Запуск:
#   ./scripts/live-ai-tests.sh
#   QWEN_API_KEY=sk-... ./scripts/live-ai-tests.sh
#
# Переменные (см. .env.example): QWEN_API_KEY (обязательна),
# QWEN_BASE_URL / QWEN_MODEL (опциональны — дефолты внутри llm).
set -euo pipefail

cd "$(dirname "$0")/.."

# Локальное окружение Go (кэш/модули внутри воркспейса), если есть.
if [ -f .tools/env.sh ]; then
  # shellcheck disable=SC1091
  . ./.tools/env.sh
fi

# .env — gitignored; загружаем молча и БЕЗ выполнения кода из файла (простой
# разбор KEY=VALUE). Уже заданные переменные окружения не переопределяются:
# экспортированный QWEN_API_KEY имеет приоритет над значением из .env.
# Ни файл, ни значения не печатаем (ключ не должен попасть в логи/терминал).
if [ -f .env ]; then
  while IFS= read -r line || [ -n "$line" ]; do
    line=${line%$'\r'} # CRLF: снимаем завершающий \r (Windows-файлы)
    case "$line" in
      ''|'#'*) continue ;;
    esac
    line=${line#export }
    key=${line%%=*}
    val=${line#*=}
    case "$key" in
      ''|*[!A-Za-z0-9_]*) continue ;;
    esac
    if [ -z "${!key:-}" ]; then
      # Снимаем обрамляющие кавычки, если значение взято в них.
      case "$val" in
        \"*\") val=${val#\"}; val=${val%\"} ;;
        \'*\') val=${val#\'}; val=${val%\'} ;;
      esac
      export "$key=$val"
    fi
  done < .env
fi

if [ -z "${QWEN_API_KEY:-}" ]; then
  echo "QWEN_API_KEY не задан: положите ключ в .env (gitignored) или экспортируйте в окружение" >&2
  exit 2
fi

# Ключ не логируем и не передаём в командную строку go test (только через env).
# -timeout 420s — запас на 9 вызовов Qwen (liveQwenTimeout 60s на тест) + Slow 10s.
# -run 'TestLiveQwen' — только live-тесты; без ключа они бы SKIP-нулись, но сюда
# мы попадаем только при заданном ключе.
exec go test -count=1 -v -timeout 420s -run 'TestLiveQwen' ./internal/agent/...

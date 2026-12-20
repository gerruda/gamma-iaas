.PHONY: run test test-live vet build fmt proto-gen

# Запуск портала в memory-режиме (без внешних сервисов).
run:
	go run ./cmd/portal

# Полный прогон тестов и статического анализа.
test:
	go test ./...
# Live-тесты ИИ-помощника против реальной Qwen (нужен QWEN_API_KEY; см. docs/06).
test-live:
	./scripts/live-ai-tests.sh
vet:
	go vet ./...
fmt:
	gofmt -l -w .

# Сборка бинаря.
build:
	mkdir -p bin
	go build -o bin/portal ./cmd/portal

# Перегенерация Go-кода из api/proto (нужны protoc + плагины).
proto-gen:
	protoc -I api/proto \
		--go_out=. --go_opt=module=gamma-iaas \
		--go-grpc_out=. --go-grpc_opt=module=gamma-iaas \
		api/proto/catalog.proto api/proto/operations.proto api/proto/ai.proto

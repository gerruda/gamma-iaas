// Package etcdx описывает контракт хранилища конфигурации сервисов
// (ключи etcd вида /gamma/services/{slug}/config/{key}).
//
// Реализации: Memory (тесты и демо без внешних сервисов) и, в перспективе,
// клиент реального etcd (отдельная задача). Контракт сознательно минимальный:
// CRUD, List по префиксу и Watch с доставкой изменений.
package etcdx

import (
	"context"
	"errors"
)

var (
	// ErrNotFound — ключ отсутствует в хранилище.
	ErrNotFound = errors.New("key not found")
	// ErrClosed — хранилище закрыто (Close).
	ErrClosed = errors.New("config store is closed")
)

// EventType — тип события Watch.
type EventType string

const (
	// EventPut — ключ создан или изменён (Set).
	EventPut EventType = "put"
	// EventDelete — ключ удалён (Delete).
	EventDelete EventType = "delete"
)

// Event — изменение ключа, доставляемое подписчикам Watch.
// Для EventDelete поле Value пустое.
type Event struct {
	Key   string    `json:"key"`
	Value string    `json:"value"`
	Type  EventType `json:"type"`
}

// ConfigStore — хранилище конфигурации сервисов.
//
// Соглашения:
//   - Get/Delete несуществующего ключа → ErrNotFound;
//   - List(ctx, prefix) возвращает копию map «ключ → значение» для всех ключей
//     с префиксом prefix (пустой prefix — все ключи);
//   - Watch(ctx, prefix) подписывается на изменения ключей с префиксом prefix:
//     события приходят в порядке записи, канал закрывается при отмене ctx или
//     вызове Close; события, не успевающие в буфер подписчика, отбрасываются,
//     чтобы медленный подписчик не блокировал Set/Delete;
//   - при отменённом ctx методы возвращают ошибку контекста.
type ConfigStore interface {
	Get(ctx context.Context, key string) (string, error)
	Set(ctx context.Context, key, value string) error
	Delete(ctx context.Context, key string) error
	List(ctx context.Context, prefix string) (map[string]string, error)
	Watch(ctx context.Context, prefix string) (<-chan Event, error)
	Close() error
}

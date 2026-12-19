package etcdx

import (
	"context"
	"strings"
	"sync"
)

// watchBufferSize — размер буфера канала подписчика Watch.
// Если подписчик не успевает читать и буфер переполнен, новые события для него
// отбрасываются: Set/Delete никогда не блокируются на медленном подписчике.
const watchBufferSize = 64

// Memory — потокобезопасная in-memory реализация ConfigStore (тесты и демо).
type Memory struct {
	mu     sync.RWMutex
	data   map[string]string
	subs   map[*subscription]struct{}
	closed bool
}

// subscription — состояние одного подписчика Watch.
type subscription struct {
	prefix string
	ch     chan Event
	done   chan struct{} // закрывается при Close хранилища
	closed bool          // ch уже закрыт (доступ только под Memory.mu)
}

var _ ConfigStore = (*Memory)(nil)

// NewMemory создаёт пустое in-memory хранилище конфигурации.
func NewMemory() ConfigStore {
	return &Memory{
		data: make(map[string]string),
		subs: make(map[*subscription]struct{}),
	}
}

// Get возвращает значение ключа. ErrNotFound, если ключа нет.
func (m *Memory) Get(ctx context.Context, key string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.closed {
		return "", ErrClosed
	}
	v, ok := m.data[key]
	if !ok {
		return "", ErrNotFound
	}
	return v, nil
}

// Set создаёт или перезаписывает ключ и рассылает подписчикам событие put.
func (m *Memory) Set(ctx context.Context, key, value string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return ErrClosed
	}
	m.data[key] = value
	m.broadcastLocked(Event{Key: key, Value: value, Type: EventPut})
	return nil
}

// Delete удаляет ключ и рассылает подписчикам событие delete.
// ErrNotFound, если ключа нет.
func (m *Memory) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return ErrClosed
	}
	if _, ok := m.data[key]; !ok {
		return ErrNotFound
	}
	delete(m.data, key)
	m.broadcastLocked(Event{Key: key, Type: EventDelete})
	return nil
}

// List возвращает копию map «ключ → значение» для ключей с префиксом prefix.
// Пустой prefix возвращает все ключи; если ничего не найдено — пустую map.
func (m *Memory) List(ctx context.Context, prefix string) (map[string]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.closed {
		return nil, ErrClosed
	}
	out := make(map[string]string)
	for k, v := range m.data {
		if strings.HasPrefix(k, prefix) {
			out[k] = v
		}
	}
	return out, nil
}

// Watch подписывается на изменения ключей с префиксом prefix.
//
// Возвращаемый канал закрывается при отмене ctx или вызове Close. Буфер канала
// ограничен (watchBufferSize); при переполнении новые события для этого
// подписчика отбрасываются — медленный подписчик не блокирует запись.
func (m *Memory) Watch(ctx context.Context, prefix string) (<-chan Event, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, ErrClosed
	}
	sub := &subscription{
		prefix: prefix,
		ch:     make(chan Event, watchBufferSize),
		done:   make(chan struct{}),
	}
	m.subs[sub] = struct{}{}
	// Горутина снимает подписку и закрывает канал при отмене ctx или Close.
	// Канал закрывается под m.mu после удаления из m.subs — поэтому
	// broadcastLocked (тоже под m.mu) не может отправить в закрытый канал.
	go func() {
		select {
		case <-ctx.Done():
		case <-sub.done:
		}
		m.mu.Lock()
		delete(m.subs, sub)
		if !sub.closed {
			close(sub.ch)
			sub.closed = true
		}
		m.mu.Unlock()
	}()
	return sub.ch, nil
}

// Close закрывает хранилище: все watch-каналы закрываются, последующие операции
// возвращают ErrClosed. Повторный вызов безопасен.
func (m *Memory) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil
	}
	m.closed = true
	for sub := range m.subs {
		delete(m.subs, sub)
		if !sub.closed {
			close(sub.ch)
			sub.closed = true
		}
		close(sub.done)
	}
	return nil
}

// broadcastLocked рассылает событие подписчикам с подходящим префиксом.
// Неблокирующая отправка: при переполненном буфере событие отбрасывается.
// Вызывается под m.mu на запись.
func (m *Memory) broadcastLocked(ev Event) {
	for sub := range m.subs {
		if !strings.HasPrefix(ev.Key, sub.prefix) {
			continue
		}
		select {
		case sub.ch <- ev:
		default: // буфер переполнен — drop, чтобы не блокировать Set/Delete
		}
	}
}

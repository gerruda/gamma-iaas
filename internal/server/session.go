package server

import (
	"crypto/rand"
	"encoding/hex"
	"sync"
	"time"
)

const sessionCookie = "gamma_session"

// Session — серверная сессия пользователя.
type Session struct {
	UserID    string
	CreatedAt time.Time
}

// SessionStore — контракт хранилища сессий (memory / redis).
type SessionStore interface {
	Create(userID string) (string, error)
	Get(id string) (Session, bool)
	Delete(id string)
	Close() error
}

// MemorySessions — потокобезопасное in-memory хранилище сессий.
type MemorySessions struct {
	mu       sync.RWMutex
	sessions map[string]Session
}

// NewMemorySessions создаёт in-memory хранилище сессий.
func NewMemorySessions() *MemorySessions {
	return &MemorySessions{sessions: make(map[string]Session)}
}

func (m *MemorySessions) Create(userID string) (string, error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	id := hex.EncodeToString(buf)
	m.mu.Lock()
	m.sessions[id] = Session{UserID: userID, CreatedAt: time.Now()}
	m.mu.Unlock()
	return id, nil
}

func (m *MemorySessions) Get(id string) (Session, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	s, ok := m.sessions[id]
	return s, ok
}

func (m *MemorySessions) Delete(id string) {
	m.mu.Lock()
	delete(m.sessions, id)
	m.mu.Unlock()
}

func (m *MemorySessions) Close() error { return nil }

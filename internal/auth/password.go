// Package auth содержит аутентификацию и RBAC-политику портала.
package auth

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
)

// HashPassword — демо-хеширование пароля (sha256).
// ВНИМАНИЕ: для реального прода нужно bcrypt/argon2; здесь демо-аккаунты.
func HashPassword(password string) string {
	sum := sha256.Sum256([]byte(password))
	return hex.EncodeToString(sum[:])
}

// CheckPassword сравнивает пароль с хешем за постоянное время.
func CheckPassword(hash, password string) bool {
	h := HashPassword(password)
	return subtle.ConstantTimeCompare([]byte(h), []byte(hash)) == 1
}

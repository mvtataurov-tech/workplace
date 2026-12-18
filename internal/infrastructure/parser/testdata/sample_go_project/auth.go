// Package auth — аутентификация пользователей по email и паролю.
// Фикстура для тестов парсера (каталог testdata игнорируется go build).
package auth

import (
	"context"
	"errors"
)

// User — зарегистрированный пользователь системы.
type User struct {
	ID    string
	Email string
}

// Validator — интерфейс валидатора учётных данных.
type Validator interface {
	Validate(ctx context.Context, email, password string) error
}

// ErrBadCredentials — причина неудачной аутентификации.
var ErrBadCredentials = errors.New("bad credentials")

// Login аутентифицирует пользователя по email и паролю.
func Login(ctx context.Context, email, password string) (*User, error) {
	u := &User{ID: "1", Email: email}
	if !u.Validate(ctx, email, password) {
		return nil, ErrBadCredentials
	}
	return u, nil
}

// Validate проверяет учётные данные пользователя.
func (u *User) Validate(ctx context.Context, email, password string) bool {
	hash := hashPassword(password)
	return len(hash) > 0 && u.Email == email
}

// hashPassword возвращает хэш пароля (заглушка).
func hashPassword(pwd string) string {
	return pwd + "-hashed"
}

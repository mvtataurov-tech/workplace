// Package tools содержит базовые инструменты AI-агента: файловые операции,
// выполнение shell-команд и запрос подтверждения у пользователя.
package tools

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
)

// SafeJoin объединяет путь с корнем проекта и защищает от path traversal:
// результат обязан находиться внутри root (относительный или абсолютный путь).
func SafeJoin(root, p string) (string, error) {
	if strings.TrimSpace(p) == "" {
		return "", fmt.Errorf("tools: пустой путь")
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("tools: корень %q: %w", root, err)
	}
	candidate := filepath.Clean(p)
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(absRoot, candidate)
	} else {
		candidate = filepath.Clean(candidate)
	}
	rel, err := filepath.Rel(absRoot, candidate)
	if err != nil {
		return "", fmt.Errorf("tools: путь %q: %w", p, err)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("tools: путь %q выходит за пределы корня проекта", p)
	}
	return candidate, nil
}

// argString извлекает обязательный строковый аргумент.
func argString(args map[string]any, key string) (string, error) {
	v, ok := args[key]
	if !ok || v == nil {
		return "", fmt.Errorf("tools: аргумент %q обязателен", key)
	}
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("tools: аргумент %q: ожидалась строка, получен %T", key, v)
	}
	return s, nil
}

// argInt извлекает необязательный числовой аргумент (float64 из JSON,
// int или json.Number).
func argInt(args map[string]any, key string) (int, bool) {
	switch n := args[key].(type) {
	case float64:
		return int(n), true
	case int:
		return n, true
	case json.Number:
		i, err := n.Int64()
		if err != nil {
			return 0, false
		}
		return int(i), true
	}
	return 0, false
}

// shq экранирует строку для POSIX shell (одинарные кавычки).
func shq(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

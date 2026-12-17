package storage

import (
	"fmt"
	"sort"
	"strings"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// Разделитель YAML front-matter.
const frontMatterDelim = "---"

// Имена известных полей front-matter.
const (
	fieldID     = "id"
	fieldType   = "type"
	fieldStatus = "status"
	fieldTitle  = "title"
)

// MarshalArtifact сериализует артефакт в Markdown с YAML front-matter:
//
//	---
//	id: epic_001
//	type: epic
//	status: draft
//	title: Система авторизации
//	author: tataurov        <- произвольная метадата
//	---
//
//	# Эпик
//	...
func MarshalArtifact(a *domain.Artifact) ([]byte, error) {
	if err := a.Validate(); err != nil {
		return nil, err
	}

	var b strings.Builder

	b.WriteString(frontMatterDelim + "\n")
	fmt.Fprintf(&b, "%s: %s\n", fieldID, a.ID)
	fmt.Fprintf(&b, "%s: %s\n", fieldType, string(a.Type))
	fmt.Fprintf(&b, "%s: %s\n", fieldStatus, string(a.Status))
	fmt.Fprintf(&b, "%s: %s\n", fieldTitle, a.Title)

	// Произвольная метадата — сортируем ключи,
	// чтобы файлы были детерминированными (удобно для diff).
	keys := make([]string, 0, len(a.Metadata))
	for k := range a.Metadata {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(&b, "%s: %s\n", k, a.Metadata[k])
	}

	b.WriteString(frontMatterDelim + "\n")

	// Тело артефакта — после пустой строки.
	if strings.TrimSpace(a.Content) != "" {
		b.WriteString("\n")
		b.WriteString(strings.TrimLeft(a.Content, "\n"))
	}

	return []byte(b.String()), nil
}

// ParseArtifact парсит Markdown с YAML front-matter и возвращает артефакт.
// Известные поля (id, type, status, title) заполняют структуру,
// неизвестные попадают в Metadata.
func ParseArtifact(data []byte) (*domain.Artifact, error) {
	fields, content, err := parseFrontMatter(data)
	if err != nil {
		return nil, err
	}

	a := &domain.Artifact{Metadata: make(map[string]string)}

	for k, v := range fields {
		switch k {
		case fieldID:
			a.ID = v
		case fieldType:
			a.Type = domain.ArtifactType(v)
		case fieldStatus:
			a.Status = domain.Status(v)
		case fieldTitle:
			a.Title = v
		default:
			// Неизвестное поле — произвольная метадата.
			a.Metadata[k] = v
		}
	}

	a.Content = content

	if err := a.Validate(); err != nil {
		return nil, err
	}
	return a, nil
}

// parseFrontMatter разделяет Markdown на плоские поля YAML front-matter
// и тело документа. Общая часть разбора артефактов и задач.
func parseFrontMatter(data []byte) (map[string]string, string, error) {
	text := string(data)

	// Файл должен начинаться с разделителя front-matter.
	prefix := frontMatterDelim + "\n"
	if !strings.HasPrefix(text, prefix) && text != frontMatterDelim+"\n" {
		return nil, "", fmt.Errorf("storage: нет YAML front-matter (ожидался --- в начале файла)")
	}
	rest := strings.TrimPrefix(text, prefix)

	// Ищем закрывающий разделитель.
	endDelim := "\n" + frontMatterDelim
	end := strings.Index(rest, endDelim)
	if end < 0 {
		return nil, "", fmt.Errorf("storage: незакрытый YAML front-matter")
	}

	fmBlock := rest[:end]
	content := strings.TrimLeft(rest[end+len(endDelim):], "\n")

	// Разбираем пары key: value (плоский YAML).
	fields := make(map[string]string)
	for i, line := range strings.Split(fmBlock, "\n") {
		line = strings.TrimSpace(line)

		// Пустые строки и комментарии пропускаем.
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		key, value, ok := strings.Cut(line, ":")
		if !ok {
			return nil, "", fmt.Errorf("storage: строка %d front-matter не формата key: value: %q", i+1, line)
		}
		fields[strings.TrimSpace(key)] = unquoteValue(strings.TrimSpace(value))
	}
	return fields, content, nil
}

// unquoteValue снимает обрамляющие кавычки со значения YAML-поля:
// version: "2" -> 2, title: 'Текст' -> Текст.
// Кавычки снимаются только если они парные (одинарные с обеих сторон).
func unquoteValue(v string) string {
	if len(v) >= 2 {
		first, last := v[0], v[len(v)-1]
		if (first == '"' && last == '"') || (first == '\'' && last == '\'') {
			return v[1 : len(v)-1]
		}
	}
	return v
}

package domain

import (
	"regexp"
	"strings"
)

// Ключи метаданных артефакта, связывающие его с внешней системой.
const (
	MetaExternalID     = "external_id"     // ID во внешней системе (WP-42, 12345)
	MetaExternalURL    = "external_url"    // ссылка на объект во внешней системе
	MetaExternalSystem = "external_system" // jira | confluence (необязательно: определяется по ID и ссылке)
)

// Названия внешних систем.
const (
	SystemJira       = "jira"
	SystemConfluence = "confluence"
)

// ExternalTask — задача во внешней системе (Jira и т.п.).
type ExternalTask struct {
	ID          string            // например, JIRA-123
	URL         string            // ссылка на задачу
	Title       string            // заголовок
	Description string            // описание
	Status      string            // To Do, In Progress, Done
	Metadata    map[string]string // доп. поля (assignee, epic_link, labels, issue_type)
}

// ExternalDocument — документ во внешней системе (страница Confluence и т.п.).
type ExternalDocument struct {
	ID      string
	URL     string
	Title   string
	Content string // Markdown (HTML внешней системы конвертируется при чтении)
}

// ExternalRef — ссылка артефакта на внешний объект.
type ExternalRef struct {
	System string // jira | confluence
	ID     string
	URL    string
}

var jiraKeyRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*-\d+$`)

// ExternalRefOf извлекает ссылку на внешний объект из метаданных артефакта.
// Возвращает false, если ни external_id, ни external_url не заданы.
// Система берётся из external_system, иначе определяется по ссылке
// («/wiki/», «/browse/») или виду ID (WP-42 — Jira, число — Confluence).
func ExternalRefOf(md map[string]string) (ExternalRef, bool) {
	ref := ExternalRef{
		ID:     strings.TrimSpace(md[MetaExternalID]),
		URL:    strings.TrimSpace(md[MetaExternalURL]),
		System: strings.ToLower(strings.TrimSpace(md[MetaExternalSystem])),
	}
	if ref.ID == "" && ref.URL == "" {
		return ExternalRef{}, false
	}
	if ref.System == "" {
		switch {
		case strings.Contains(ref.URL, "/wiki/"):
			ref.System = SystemConfluence
		case strings.Contains(ref.URL, "/browse/"):
			ref.System = SystemJira
		case jiraKeyRe.MatchString(ref.ID):
			ref.System = SystemJira
		case ref.ID != "" && strings.Trim(ref.ID, "0123456789") == "":
			ref.System = SystemConfluence
		}
	}
	return ref, true
}

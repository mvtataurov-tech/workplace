package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// Jira — клиент Jira REST API (v3 и v2). Реализует MCPClient: задачи как
// инструменты (создать, сменить статус), задачи как ресурсы (прочитать,
// найти) — описание задачи возвращается как документ.
type Jira struct {
	c          *httpClient
	site       string // корень сайта для ссылок: https://company.atlassian.net
	projectKey string
	issueType  string
	statusMap  map[string]string // статус трекера → статус Jira
}

var _ MCPClient = (*Jira)(nil)

// NewJira создаёт клиент по конфигурации; токен читается из окружения.
// retry может быть nil (значения по умолчанию, как у LLM-клиента).
func NewJira(cfg JiraConfig, retry *llm.RetryConfig) (*Jira, error) {
	r, err := cfg.ServiceConfig.resolve("jira")
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(cfg.ProjectKey) == "" {
		return nil, fmt.Errorf("mcp: jira: не задан project_key")
	}
	site := r.baseURL
	if i := strings.Index(site, "/rest/"); i >= 0 {
		site = site[:i]
	}
	it := strings.TrimSpace(cfg.IssueType)
	if it == "" {
		it = "Task"
	}
	statuses := map[string]string{"draft": "To Do", "in_progress": "In Progress", "done": "Done"}
	for k, v := range cfg.StatusMap {
		if v = strings.TrimSpace(v); v != "" {
			statuses[strings.ToLower(strings.TrimSpace(k))] = v
		}
	}
	return &Jira{
		c: newHTTPClient("jira", r, retry), site: site,
		projectKey: strings.TrimSpace(cfg.ProjectKey), issueType: it, statusMap: statuses,
	}, nil
}

// Name — имя клиента.
func (j *Jira) Name() string { return domain.SystemJira }

func (j *Jira) browseURL(key string) string { return j.site + "/browse/" + key }

// CreateTask создаёт задачу в проекте из конфигурации. В результате —
// ключ (WP-42) и ссылка, которые вызывающий сохраняет в метаданных артефакта.
// Необязательные Metadata: issue_type, labels (через запятую).
func (j *Jira) CreateTask(ctx context.Context, task domain.ExternalTask) (*domain.ExternalTask, error) {
	if strings.TrimSpace(task.Title) == "" {
		return nil, fmt.Errorf("mcp: jira: пустой заголовок задачи")
	}
	issueType := j.issueType
	if v := strings.TrimSpace(task.Metadata["issue_type"]); v != "" {
		issueType = v
	}
	fields := map[string]any{
		"project":     map[string]string{"key": j.projectKey},
		"summary":     oneLine(task.Title),
		"issuetype":   map[string]string{"name": issueType},
		"description": adfDocument(task.Description),
	}
	if v := task.Metadata["labels"]; strings.TrimSpace(v) != "" {
		var labels []string
		for _, l := range strings.Split(v, ",") {
			if l = strings.ReplaceAll(strings.TrimSpace(l), " ", "-"); l != "" {
				labels = append(labels, l)
			}
		}
		fields["labels"] = labels
	}

	var created struct {
		ID  string `json:"id"`
		Key string `json:"key"`
	}
	if err := j.c.do(ctx, http.MethodPost, "/issue", map[string]any{"fields": fields}, &created); err != nil {
		return nil, err
	}
	if created.Key == "" {
		return nil, fmt.Errorf("mcp: jira: в ответе нет ключа задачи")
	}
	out := task
	out.ID = created.Key
	out.URL = j.browseURL(created.Key)
	if out.Status == "" {
		out.Status = "To Do"
	}
	return &out, nil
}

// PushStatus переводит задачу в статус, соответствующий статусу трекера
// (draft, in_progress, done) по таблице status_map. Статус трекера —
// источник истины: состояние Jira перезаписывается.
func (j *Jira) PushStatus(ctx context.Context, taskID, trackerStatus string) error {
	target, ok := j.statusMap[strings.ToLower(strings.TrimSpace(trackerStatus))]
	if !ok {
		return fmt.Errorf("mcp: jira: нет соответствия для статуса %q (status_map)", trackerStatus)
	}
	return j.UpdateTaskStatus(ctx, taskID, target)
}

// UpdateTaskStatus переводит задачу через Transition API: ищет переход,
// имя которого или целевого статуса совпадает с newStatus (без учёта регистра).
func (j *Jira) UpdateTaskStatus(ctx context.Context, taskID, newStatus string) error {
	key := url.PathEscape(strings.TrimSpace(taskID))

	// Задача уже в нужном статусе: перехода из него в него нет, это не ошибка.
	var cur jiraIssue
	if err := j.c.do(ctx, http.MethodGet, "/issue/"+key+"?fields=status", nil, &cur); err != nil {
		return err
	}
	if strings.EqualFold(cur.Fields.Status.Name, newStatus) {
		return nil
	}

	var list struct {
		Transitions []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
			To   struct {
				Name string `json:"name"`
			} `json:"to"`
		} `json:"transitions"`
	}
	if err := j.c.do(ctx, http.MethodGet, "/issue/"+key+"/transitions", nil, &list); err != nil {
		return err
	}
	var names []string
	for _, t := range list.Transitions {
		if strings.EqualFold(t.To.Name, newStatus) || strings.EqualFold(t.Name, newStatus) {
			return j.c.do(ctx, http.MethodPost, "/issue/"+key+"/transitions",
				map[string]any{"transition": map[string]string{"id": t.ID}}, nil)
		}
		names = append(names, t.To.Name)
	}
	return fmt.Errorf("mcp: jira: %s: нет перехода в статус %q (доступны: %s)", taskID, newStatus, strings.Join(names, ", "))
}

type jiraIssue struct {
	Key    string `json:"key"`
	Fields struct {
		Summary     string          `json:"summary"`
		Description json.RawMessage `json:"description"`
		Status      struct {
			Name string `json:"name"`
		} `json:"status"`
	} `json:"fields"`
}

func (j *Jira) toDocument(i jiraIssue) domain.ExternalDocument {
	body := descriptionText(i.Fields.Description)
	if i.Fields.Status.Name != "" {
		body = "Статус: " + i.Fields.Status.Name + "\n\n" + body
	}
	return domain.ExternalDocument{
		ID: i.Key, URL: j.browseURL(i.Key), Title: i.Key + ": " + i.Fields.Summary, Content: strings.TrimSpace(body),
	}
}

// GetDocument читает задачу как документ (заголовок, статус, описание).
func (j *Jira) GetDocument(ctx context.Context, docID string) (*domain.ExternalDocument, error) {
	var issue jiraIssue
	path := "/issue/" + url.PathEscape(strings.TrimSpace(docID)) + "?fields=summary,description,status"
	if err := j.c.do(ctx, http.MethodGet, path, nil, &issue); err != nil {
		return nil, err
	}
	doc := j.toDocument(issue)
	return &doc, nil
}

// SearchDocuments ищет задачи проекта по тексту (JQL: text ~ "...").
func (j *Jira) SearchDocuments(ctx context.Context, query string) ([]domain.ExternalDocument, error) {
	jql := fmt.Sprintf(`project = "%s" AND text ~ "%s" ORDER BY updated DESC`, j.projectKey, jqlEscape(query))
	var res struct {
		Issues []jiraIssue `json:"issues"`
	}
	path := "/search?maxResults=10&fields=summary,description,status&jql=" + url.QueryEscape(jql)
	if err := j.c.do(ctx, http.MethodGet, path, nil, &res); err != nil {
		return nil, err
	}
	docs := make([]domain.ExternalDocument, 0, len(res.Issues))
	for _, i := range res.Issues {
		docs = append(docs, j.toDocument(i))
	}
	return docs, nil
}

func jqlEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(oneLine(s))
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// adfDocument строит описание в формате Atlassian Document Format (Jira v3):
// каждый непустой абзац исходного текста — отдельный paragraph.
func adfDocument(text string) map[string]any {
	var content []any
	for _, para := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n\n") {
		para = strings.TrimSpace(para)
		if para == "" {
			continue
		}
		content = append(content, map[string]any{
			"type":    "paragraph",
			"content": []any{map[string]any{"type": "text", "text": para}},
		})
	}
	if content == nil {
		content = []any{map[string]any{"type": "paragraph", "content": []any{}}}
	}
	return map[string]any{"type": "doc", "version": 1, "content": content}
}

// descriptionText превращает описание (строка API v2 или ADF API v3) в текст.
func descriptionText(raw json.RawMessage) string {
	raw = json.RawMessage(strings.TrimSpace(string(raw)))
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var node map[string]any
	if json.Unmarshal(raw, &node) != nil {
		return ""
	}
	var b strings.Builder
	adfText(&b, node)
	return strings.TrimSpace(b.String())
}

func adfText(b *strings.Builder, node map[string]any) {
	if t, ok := node["text"].(string); ok {
		b.WriteString(t)
	}
	kind, _ := node["type"].(string)
	if kind == "hardBreak" {
		b.WriteString("\n")
	}
	if kind == "listItem" {
		b.WriteString("- ")
	}
	children, _ := node["content"].([]any)
	for _, c := range children {
		if m, ok := c.(map[string]any); ok {
			adfText(b, m)
		}
	}
	switch kind {
	case "paragraph", "heading", "listItem", "codeBlock", "blockquote":
		b.WriteString("\n")
	}
}

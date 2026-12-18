package mcp

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// Confluence — клиент Confluence REST API: чтение страниц требований.
// Инструменты записи не поддерживаются (ErrUnsupported).
type Confluence struct {
	c        *httpClient
	spaceKey string
}

var _ MCPClient = (*Confluence)(nil)

// NewConfluence создаёт клиент по конфигурации; токен читается из окружения.
func NewConfluence(cfg ConfluenceConfig, retry *llm.RetryConfig) (*Confluence, error) {
	r, err := cfg.ServiceConfig.resolve("confluence")
	if err != nil {
		return nil, err
	}
	return &Confluence{c: newHTTPClient("confluence", r, retry), spaceKey: strings.TrimSpace(cfg.SpaceKey)}, nil
}

// Name — имя клиента.
func (c *Confluence) Name() string { return domain.SystemConfluence }

type confluencePage struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Body  struct {
		Storage struct {
			Value string `json:"value"`
		} `json:"storage"`
	} `json:"body"`
	Links struct {
		Base  string `json:"base"`
		WebUI string `json:"webui"`
	} `json:"_links"`
}

func (p confluencePage) document(fallbackBase string) domain.ExternalDocument {
	base := p.Links.Base
	if base == "" {
		base = fallbackBase
	}
	return domain.ExternalDocument{
		ID: p.ID, Title: p.Title,
		URL:     base + p.Links.WebUI,
		Content: HTMLToMarkdown(p.Body.Storage.Value),
	}
}

// siteBase — адрес Confluence без «/rest/api» (для ссылок).
func (c *Confluence) siteBase() string {
	base := c.c.cfg.baseURL
	if i := strings.Index(base, "/rest/"); i >= 0 {
		base = base[:i]
	}
	return base
}

// GetDocument читает страницу (GET /content/{id}?expand=body.storage) и
// конвертирует её HTML в Markdown.
func (c *Confluence) GetDocument(ctx context.Context, docID string) (*domain.ExternalDocument, error) {
	var page confluencePage
	path := "/content/" + url.PathEscape(strings.TrimSpace(docID)) + "?expand=body.storage"
	if err := c.c.do(ctx, http.MethodGet, path, nil, &page); err != nil {
		return nil, err
	}
	doc := page.document(c.siteBase())
	return &doc, nil
}

// SearchDocuments ищет страницы по тексту (CQL) в пространстве из конфигурации.
func (c *Confluence) SearchDocuments(ctx context.Context, query string) ([]domain.ExternalDocument, error) {
	cql := fmt.Sprintf(`type = page AND text ~ "%s"`, jqlEscape(query))
	if c.spaceKey != "" {
		cql = fmt.Sprintf(`space = "%s" AND `, jqlEscape(c.spaceKey)) + cql
	}
	var res struct {
		Results []confluencePage `json:"results"`
	}
	path := "/content/search?limit=10&expand=body.storage&cql=" + url.QueryEscape(cql)
	if err := c.c.do(ctx, http.MethodGet, path, nil, &res); err != nil {
		return nil, err
	}
	docs := make([]domain.ExternalDocument, 0, len(res.Results))
	for _, p := range res.Results {
		docs = append(docs, p.document(c.siteBase()))
	}
	return docs, nil
}

// CreateTask не поддерживается Confluence.
func (c *Confluence) CreateTask(context.Context, domain.ExternalTask) (*domain.ExternalTask, error) {
	return nil, fmt.Errorf("%w: confluence не создаёт задачи", ErrUnsupported)
}

// UpdateTaskStatus не поддерживается Confluence.
func (c *Confluence) UpdateTaskStatus(context.Context, string, string) error {
	return fmt.Errorf("%w: confluence не меняет статусы", ErrUnsupported)
}

package mcp

import (
	"context"
	"errors"
	"fmt"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// Registry — набор настроенных клиентов. Реализует выборку внешнего
// содержимого по ссылке артефакта (ExternalRef) для Context Builder.
type Registry struct {
	clients map[string]MCPClient
	gateway *Gateway
}

// NewRegistry создаёт реестр из готовых клиентов (ключ — имя системы).
func NewRegistry(clients ...MCPClient) *Registry {
	r := &Registry{clients: make(map[string]MCPClient, len(clients))}
	for _, c := range clients {
		r.clients[c.Name()] = c
	}
	return r
}

// NewRegistryFromConfig создаёт клиентов для включённых секций. Если
// включённая система настроена неверно (нет токена и т.п.), остальные всё
// равно создаются; ошибки возвращаются объединённо. Пустой реестр — nil.
func NewRegistryFromConfig(cfg Config) (*Registry, error) {
	var clients []MCPClient
	var errs []error
	if j := cfg.Jira; j != nil && j.Enabled {
		if c, err := NewJira(*j, cfg.Retry); err != nil {
			errs = append(errs, err)
		} else {
			clients = append(clients, c)
		}
	}
	if cf := cfg.Confluence; cf != nil && cf.Enabled {
		if c, err := NewConfluence(*cf, cfg.Retry); err != nil {
			errs = append(errs, err)
		} else {
			clients = append(clients, c)
		}
	}
	var gw *Gateway
	if g := cfg.Gateway; g != nil && g.Enabled {
		if c, err := NewGateway(*g, cfg.Retry); err != nil {
			errs = append(errs, err)
		} else {
			gw = c
		}
	}
	if len(clients) == 0 && gw == nil {
		return nil, errors.Join(errs...)
	}
	r := NewRegistry(clients...)
	r.gateway = gw
	return r, errors.Join(errs...)
}

// LoadRegistry читает секцию mcp файла path и создаёт реестр. Нет секции
// или включённых систем — (nil, nil).
func LoadRegistry(path string) (*Registry, error) {
	cfg, err := LoadConfig(path)
	if err != nil {
		return nil, err
	}
	return NewRegistryFromConfig(cfg)
}

// Client возвращает клиента системы (jira | confluence).
func (r *Registry) Client(system string) (MCPClient, bool) {
	if r == nil {
		return nil, false
	}
	c, ok := r.clients[system]
	return c, ok
}

// Tools возвращает клиента для действий (Jira), если он настроен.
func (r *Registry) Tools() (ToolProvider, bool) {
	c, ok := r.Client(domain.SystemJira)
	return c, ok
}

// Jira возвращает клиент Jira, если он настроен.
func (r *Registry) Jira() (*Jira, bool) {
	c, ok := r.Client(domain.SystemJira)
	if !ok {
		return nil, false
	}
	j, ok := c.(*Jira)
	return j, ok
}

// Gateway возвращает клиент MCP-шлюза, если он настроен.
func (r *Registry) Gateway() (*Gateway, bool) {
	if r == nil || r.gateway == nil {
		return nil, false
	}
	return r.gateway, true
}

// FetchExternal читает документ, на который ссылается артефакт.
func (r *Registry) FetchExternal(ctx context.Context, ref domain.ExternalRef) (*domain.ExternalDocument, error) {
	c, ok := r.Client(ref.System)
	if !ok {
		return nil, fmt.Errorf("mcp: система %q не настроена", ref.System)
	}
	if ref.ID == "" {
		return nil, fmt.Errorf("mcp: у ссылки %q не задан external_id", ref.URL)
	}
	return c.GetDocument(ctx, ref.ID)
}

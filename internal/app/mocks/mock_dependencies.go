// Package mocks содержит моки внешних зависимостей на testify/mock:
// LLM-провайдер, git-провайдер и хранилище артефактов. Моки структурно
// удовлетворяют интерфейсам, которые принимают сервисы слоя app.
package mocks

import (
	"context"

	"github.com/stretchr/testify/mock"

	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/git"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/storage"
)

// Проверки реализации интерфейсов на этапе компиляции.
var (
	_ llm.LLMProvider       = (*MockLLMProvider)(nil)
	_ git.GitProvider       = (*MockGitProvider)(nil)
	_ storage.ArtifactStore = (*MockArtifactStore)(nil)
)

// MockLLMProvider — мок llm.LLMProvider.
type MockLLMProvider struct{ mock.Mock }

// Chat возвращает заранее заданный ответ или ошибку.
func (m *MockLLMProvider) Chat(ctx context.Context, messages []llm.Message, opts llm.ChatOptions) (*llm.Response, error) {
	args := m.Called(ctx, messages, opts)
	resp, _ := args.Get(0).(*llm.Response)
	return resp, args.Error(1)
}

// Stream возвращает заранее заданный канал или ошибку.
func (m *MockLLMProvider) Stream(ctx context.Context, messages []llm.Message, opts llm.ChatOptions) (<-chan llm.StreamChunk, error) {
	args := m.Called(ctx, messages, opts)
	ch, _ := args.Get(0).(<-chan llm.StreamChunk)
	return ch, args.Error(1)
}

// ChatWithTools имитирует запрос с Function Calling: заранее заданный ответ
// (возможно с ToolCalls) или ошибку.
func (m *MockLLMProvider) ChatWithTools(ctx context.Context, messages []llm.Message, tools []llm.Tool, opts llm.ChatOptions) (*llm.Response, error) {
	args := m.Called(ctx, messages, tools, opts)
	resp, _ := args.Get(0).(*llm.Response)
	return resp, args.Error(1)
}

// MockGitProvider — мок git.GitProvider.
type MockGitProvider struct{ mock.Mock }

// Init имитирует git init.
func (m *MockGitProvider) Init() error { return m.Called().Error(0) }

// CreateBranch имитирует создание ветки.
func (m *MockGitProvider) CreateBranch(name string) error { return m.Called(name).Error(0) }

// Checkout имитирует переключение ветки.
func (m *MockGitProvider) Checkout(branch string) error { return m.Called(branch).Error(0) }

// Commit имитирует коммит.
func (m *MockGitProvider) Commit(message string, files []string) error {
	return m.Called(message, files).Error(0)
}

// CreatePullRequest имитирует создание pull request.
func (m *MockGitProvider) CreatePullRequest(title, body, source, target string) (*git.PullRequest, error) {
	args := m.Called(title, body, source, target)
	pr, _ := args.Get(0).(*git.PullRequest)
	return pr, args.Error(1)
}

// GetCurrentBranch возвращает имя ветки.
func (m *MockGitProvider) GetCurrentBranch() (string, error) {
	args := m.Called()
	return args.String(0), args.Error(1)
}

// MockArtifactStore — мок storage.ArtifactStore.
type MockArtifactStore struct{ mock.Mock }

// Save имитирует сохранение.
func (m *MockArtifactStore) Save(a *domain.Artifact) error { return m.Called(a).Error(0) }

// Load возвращает заданный артефакт или ошибку.
func (m *MockArtifactStore) Load(id string) (*domain.Artifact, error) {
	args := m.Called(id)
	a, _ := args.Get(0).(*domain.Artifact)
	return a, args.Error(1)
}

// UpdateStatus имитирует смену статуса.
func (m *MockArtifactStore) UpdateStatus(id string, status domain.Status) error {
	return m.Called(id, status).Error(0)
}

// ListByStage возвращает заданный список артефактов этапа или ошибку.
func (m *MockArtifactStore) ListByStage(stage domain.Stage) ([]*domain.Artifact, error) {
	args := m.Called(stage)
	list, _ := args.Get(0).([]*domain.Artifact)
	return list, args.Error(1)
}

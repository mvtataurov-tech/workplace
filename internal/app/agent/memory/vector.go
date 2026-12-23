package memory

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"sync"
)

// --- Embedder -------------------------------------------------------------------

// Embedder — преобразование текстов в векторы эмбеддингов.
type Embedder interface {
	Embed(ctx context.Context, texts []string) ([][]float32, error)
}

// HTTPEmbedder — эмбеддинги через OpenAI-совместимый эндпоинт /v1/embeddings
// (LM Studio, Ollama, vLLM и т.п.).
type HTTPEmbedder struct {
	BaseURL string // полный URL эндпоинта, например http://localhost:1234/v1/embeddings
	Model   string
	APIKey  string // пусто — без заголовка Authorization
	Client  *http.Client
}

var _ Embedder = (*HTTPEmbedder)(nil)

// Embed возвращает векторы в порядке входных текстов.
func (e *HTTPEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if e.BaseURL == "" {
		return nil, fmt.Errorf("memory: embedder без BaseURL")
	}
	body := map[string]any{"model": e.Model, "input": texts}

	var resp struct {
		Data []struct {
			Embedding []float64 `json:"embedding"`
		} `json:"data"`
	}
	if err := postJSON(ctx, e.httpClient(), e.BaseURL, body, &resp); err != nil {
		return nil, fmt.Errorf("memory: эмбеддинги: %w", err)
	}
	if len(resp.Data) != len(texts) {
		return nil, fmt.Errorf("memory: эмбеддинги: получено %d векторов на %d текстов",
			len(resp.Data), len(texts))
	}
	out := make([][]float32, len(resp.Data))
	for i, d := range resp.Data {
		vec := make([]float32, len(d.Embedding))
		for j, v := range d.Embedding {
			vec[j] = float32(v)
		}
		out[i] = vec
	}
	return out, nil
}

func (e *HTTPEmbedder) httpClient() *http.Client {
	if e.Client != nil {
		return e.Client
	}
	return http.DefaultClient
}

// --- VectorStore ----------------------------------------------------------------

// Point — точка векторного хранилища.
type Point struct {
	ID      int64
	Vector  []float32
	Payload MemoryEntry
	Score   float64 // заполняется только в результатах Search
}

// VectorStore — хранилище векторов; реализация: QdrantClient (HTTP API).
type VectorStore interface {
	Upsert(ctx context.Context, points []Point) error
	Search(ctx context.Context, vector []float32, limit int) ([]Point, error)
	Delete(ctx context.Context, ids []int64) error
	Scroll(ctx context.Context, offset int64, limit int) ([]Point, error)
}

// --- QdrantClient ---------------------------------------------------------------

// QdrantClient — клиент подмножества Qdrant HTTP API: создание коллекции,
// upsert/search/delete/scroll точек. Коллекция создаётся лениво при первом
// Upsert с размером вектора из первой точки.
type QdrantClient struct {
	BaseURL    string
	Collection string
	Client     *http.Client

	mu      sync.Mutex
	ensured bool
}

var _ VectorStore = (*QdrantClient)(nil)

// NewQdrantClient создаёт клиент к коллекции collection на сервере baseURL.
func NewQdrantClient(baseURL, collection string) *QdrantClient {
	return &QdrantClient{BaseURL: baseURL, Collection: collection, Client: http.DefaultClient}
}

func (q *QdrantClient) httpClient() *http.Client {
	if q.Client != nil {
		return q.Client
	}
	return http.DefaultClient
}

func (q *QdrantClient) collectionPath(suffix string) string {
	return "/collections/" + url.PathEscape(q.Collection) + suffix
}

// ensure создаёт коллекцию, если её ещё нет (однократно на клиент).
func (q *QdrantClient) ensure(ctx context.Context, dim int) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.ensured {
		return nil
	}

	status, body, err := q.raw(ctx, http.MethodGet, q.collectionPath(""), nil)
	if err != nil {
		return fmt.Errorf("memory: qdrant проверка коллекции: %w", err)
	}
	if status == http.StatusOK {
		q.ensured = true
		return nil
	}

	create := map[string]any{
		"vectors": map[string]any{"size": dim, "distance": "Cosine"},
	}
	status, body, err = q.raw(ctx, http.MethodPut, q.collectionPath(""), create)
	if err != nil {
		return fmt.Errorf("memory: qdrant создание коллекции: %w", err)
	}
	if status >= 400 && !bytes.Contains(body, []byte("exist")) {
		return fmt.Errorf("memory: qdrant создание коллекции: HTTP %d: %s", status, snippet(body))
	}
	q.ensured = true
	return nil
}

// Upsert вставляет/обновляет точки (коллекция создаётся лениво).
func (q *QdrantClient) Upsert(ctx context.Context, points []Point) error {
	if len(points) == 0 || len(points[0].Vector) == 0 {
		return nil
	}
	if err := q.ensure(ctx, len(points[0].Vector)); err != nil {
		return err
	}
	raw := make([]map[string]any, 0, len(points))
	for _, p := range points {
		raw = append(raw, map[string]any{
			"id":      p.ID,
			"vector":  p.Vector,
			"payload": p.Payload,
		})
	}
	if err := postJSON(ctx, q.httpClient(), q.BaseURL+q.collectionPath("/points"),
		map[string]any{"points": raw}, nil); err != nil {
		return fmt.Errorf("memory: qdrant upsert: %w", err)
	}
	return nil
}

// Search возвращает ближайшие точки с payload и score.
func (q *QdrantClient) Search(ctx context.Context, vector []float32, limit int) ([]Point, error) {
	if limit <= 0 {
		limit = 5
	}
	var hits []struct {
		ID      int64         `json:"id"`
		Score   float64       `json:"score"`
		Payload MemoryEntry   `json:"payload"`
	}
	body := map[string]any{
		"vector":       vector,
		"limit":        limit,
		"with_payload": true,
	}
	if err := postJSON(ctx, q.httpClient(), q.BaseURL+q.collectionPath("/points/search"), body, &hits); err != nil {
		return nil, fmt.Errorf("memory: qdrant search: %w", err)
	}
	out := make([]Point, 0, len(hits))
	for _, h := range hits {
		out = append(out, Point{ID: h.ID, Payload: h.Payload, Score: h.Score})
	}
	return out, nil
}

// Delete удаляет точки по идентификаторам.
func (q *QdrantClient) Delete(ctx context.Context, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	raw := make([]int64, 0, len(ids))
	raw = append(raw, ids...)
	if err := postJSON(ctx, q.httpClient(), q.BaseURL+q.collectionPath("/points/delete"),
		map[string]any{"points": raw}, nil); err != nil {
		return fmt.Errorf("memory: qdrant delete: %w", err)
	}
	return nil
}

// Scroll возвращает страницу точек, начиная с offset (исключая его).
func (q *QdrantClient) Scroll(ctx context.Context, offset int64, limit int) ([]Point, error) {
	if limit <= 0 {
		limit = 100
	}
	var resp struct {
		Result struct {
			Points []struct {
				ID      int64       `json:"id"`
				Payload MemoryEntry `json:"payload"`
			} `json:"points"`
		} `json:"result"`
	}
	body := map[string]any{
		"limit":        limit,
		"offset":       offset,
		"with_payload": true,
	}
	if err := postJSON(ctx, q.httpClient(), q.BaseURL+q.collectionPath("/points/scroll"), body, &resp); err != nil {
		return nil, fmt.Errorf("memory: qdrant scroll: %w", err)
	}
	out := make([]Point, 0, len(resp.Result.Points))
	for _, p := range resp.Result.Points {
		out = append(out, Point{ID: p.ID, Payload: p.Payload})
	}
	return out, nil
}

// raw выполняет запрос и возвращает статус, тело и ошибку транспорта.
func (q *QdrantClient) raw(ctx context.Context, method, path string, body any) (int, []byte, error) {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, q.BaseURL+path, rdr)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := q.httpClient().Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _, _ = io.Copy(io.Discard, resp.Body); _ = resp.Body.Close() }()
	data, rerr := io.ReadAll(resp.Body)
	if rerr != nil {
		return resp.StatusCode, nil, rerr
	}
	return resp.StatusCode, data, nil
}

// --- VectorMemory ---------------------------------------------------------------

// VectorMemory — долгосрочная память поверх векторного хранилища (AGENT-MEM-02b):
// контент эмбеддится через Embedder и хранится как точки VectorStore; поиск —
// семантический по близости векторов запроса.
type VectorMemory struct {
	embed Embedder
	store VectorStore
}

var _ LongTermMemory = (*VectorMemory)(nil)

// NewVectorMemory создаёт векторную память.
func NewVectorMemory(embed Embedder, store VectorStore) *VectorMemory {
	return &VectorMemory{embed: embed, store: store}
}

// pointID — детерминированный положительный идентификатор точки по ключу.
func pointID(key string) int64 {
	sum := sha256.Sum256([]byte(key))
	return int64(binary.BigEndian.Uint64(sum[:8]) >> 1)
}

// Store эмбедит контент и сохраняет точку.
func (m *VectorMemory) Store(key string, content string, metadata map[string]any) error {
	if key == "" {
		return fmt.Errorf("%w: store", ErrEmptyKey)
	}
	vecs, err := m.embed.Embed(context.Background(), []string{content})
	if err != nil {
		return err
	}
	entry := MemoryEntry{Key: key, Content: content, Metadata: metadata}
	return m.store.Upsert(context.Background(), []Point{{
		ID: pointID(key), Vector: vecs[0], Payload: entry,
	}})
}

// Search — семантический поиск по вектору запроса.
func (m *VectorMemory) Search(query string, limit int) ([]MemoryEntry, error) {
	vecs, err := m.embed.Embed(context.Background(), []string{query})
	if err != nil {
		return nil, err
	}
	hits, err := m.store.Search(context.Background(), vecs[0], limit)
	if err != nil {
		return nil, err
	}
	out := make([]MemoryEntry, 0, len(hits))
	for _, h := range hits {
		e := h.Payload
		e.Score = h.Score
		out = append(out, e)
	}
	return out, nil
}

// Delete удаляет точку по ключу.
func (m *VectorMemory) Delete(key string) error {
	if key == "" {
		return fmt.Errorf("%w: delete", ErrEmptyKey)
	}
	return m.store.Delete(context.Background(), []int64{pointID(key)})
}

// List — все записи (постраничный scroll), недавние первыми.
func (m *VectorMemory) List() ([]MemoryEntry, error) {
	var out []MemoryEntry
	offset := int64(0)
	for page := 0; page < 100; page++ {
		points, err := m.store.Scroll(context.Background(), offset, 100)
		if err != nil {
			return nil, err
		}
		for _, p := range points {
			out = append(out, p.Payload)
		}
		if len(points) < 100 {
			break
		}
		offset = points[len(points)-1].ID + 1
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

// --- HTTP-хелпер -----------------------------------------------------------------

// postJSON отправляет POST с JSON-телом и разбирает ответ в out (out может быть nil).
func postJSON(ctx context.Context, client *http.Client, endpoint string, body any, out any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _, _ = io.Copy(io.Discard, resp.Body); _ = resp.Body.Close() }()

	respBody, rerr := io.ReadAll(resp.Body)
	if rerr != nil {
		return rerr
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, snippet(respBody))
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(respBody, out)
}

// snippet — первые 200 байт тела ответа для сообщений об ошибках.
func snippet(b []byte) string {
	const max = 200
	if len(b) <= max {
		return string(b)
	}
	return string(b[:max]) + "…"
}

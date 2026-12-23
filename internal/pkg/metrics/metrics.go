// Package metrics — лёгкие Prometheus-совместимые метрики workplace:
// гистограммы длительностей операций, счётчики ошибок и гейджи, с экспозицией
// в текстовом формате Prometheus (GET /metrics) — без внешних зависимостей.
//
// Базовый набор точек использования:
//
//	metrics.ObserveOp("storage.list_by_stage", elapsed)
//	metrics.IncErrors("git.commit", "exec")
//	metrics.Default.SetGauge("workplace_sessions_active", nil, n)
//	metrics.Default.Register(func() []metrics.Sample { ... }) // динамические гейджи
//
// Экспозиция отдаётся через observability.Start (pprof + /metrics).
package metrics

import (
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Sample — единичное значение метрики с метками (для динамических коллекторов).
type Sample struct {
	Name   string
	Labels map[string]string
	Value  float64
}

// defaultBuckets — границы гистограмм длительностей в секундах.
// Покрывают путь от миллисекунд (file I/O, git-команды) до минут (LLM-запросы).
var defaultBuckets = []float64{
	0.0005, 0.001, 0.0025, 0.005,
	0.01, 0.025, 0.05, 0.1,
	0.25, 0.5, 1, 2.5,
	5, 10, 30, 60,
}

// histogram — гистограмма с некумулятивными счётчиками по корзинам.
type histogram struct {
	counts []uint64
	sum    float64
	count  uint64
}

func newHistogram() *histogram {
	return &histogram{counts: make([]uint64, len(defaultBuckets))}
}

// observe добавляет наблюдение. Значения больше последней границы попадают
// только в sum/count и bucket +Inf.
func (h *histogram) observe(d time.Duration) {
	v := d.Seconds()
	for i, bound := range defaultBuckets {
		if v <= bound {
			h.counts[i]++
			break
		}
	}
	h.sum += v
	h.count++
}

// histogramEntry — гистограмма с её именем и метками.
type histogramEntry struct {
	name   string
	labels map[string]string
	hist   *histogram
}

// valueEntry — значение счётчика или гейджа с именем и метками.
type valueEntry struct {
	name   string
	labels map[string]string
	value  float64
}

// Registry — потокобезопасный набор метрик одного процесса.
type Registry struct {
	mu         sync.Mutex
	histograms map[string]*histogramEntry
	counters   map[string]*valueEntry
	gauges     map[string]*valueEntry
	collectors []func() []Sample
}

// NewRegistry создаёт пустой реестр.
func NewRegistry() *Registry {
	return &Registry{
		histograms: map[string]*histogramEntry{},
		counters:   map[string]*valueEntry{},
		gauges:     map[string]*valueEntry{},
	}
}

// Default — глобальный реестр процесса. Пакетные хелперы (ObserveOp, IncErrors)
// пишут в него; /metrics экспонирует его же.
var Default = NewRegistry()

// Observe регистрирует длительность операции name с метками labels.
func (r *Registry) Observe(name string, labels map[string]string, d time.Duration) {
	key := metricKey(name, labels)
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.histograms[key]
	if !ok {
		e = &histogramEntry{name: name, labels: copyLabels(labels), hist: newHistogram()}
		r.histograms[key] = e
	}
	e.hist.observe(d)
}

// IncCounter увеличивает счётчик name на delta.
func (r *Registry) IncCounter(name string, labels map[string]string, delta float64) {
	key := metricKey(name, labels)
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.counters[key]
	if !ok {
		e = &valueEntry{name: name, labels: copyLabels(labels)}
		r.counters[key] = e
	}
	e.value += delta
}

// SetGauge устанавливает абсолютное значение гейджа.
func (r *Registry) SetGauge(name string, labels map[string]string, v float64) {
	key := metricKey(name, labels)
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.gauges[key]
	if !ok {
		e = &valueEntry{name: name, labels: copyLabels(labels)}
		r.gauges[key] = e
	}
	e.value = v
}

// AddGauge прибавляет delta к гейджу (инкрементально: активные сессии,
// запросы in-flight и т.п.).
func (r *Registry) AddGauge(name string, labels map[string]string, delta float64) {
	key := metricKey(name, labels)
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.gauges[key]
	if !ok {
		e = &valueEntry{name: name, labels: copyLabels(labels)}
		r.gauges[key] = e
	}
	e.value += delta
}

// Register добавляет коллектор: при каждой экспозиции он вызывается и его
// сэмплы включаются в вывод. Нужен для значений, которые нельзя удержать
// инкрементально (статистика файлового кэша, длина очередей).
func (r *Registry) Register(fn func() []Sample) {
	if fn == nil {
		return
	}
	r.mu.Lock()
	r.collectors = append(r.collectors, fn)
	r.mu.Unlock()
}

// Handler возвращает http.Handler с текстовой экспозицией реестра.
func (r *Registry) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_, _ = w.Write(r.Encode())
	})
}

// Encode сериализует реестр в текстовый формат Prometheus.
func (r *Registry) Encode() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()

	var b strings.Builder

	// Гистограммы: bucket-линии с кумулятивными счётчиками + sum/count/+Inf.
	hkeys := make([]string, 0, len(r.histograms))
	for k := range r.histograms {
		hkeys = append(hkeys, k)
	}
	sort.Strings(hkeys)
	for _, k := range hkeys {
		e := r.histograms[k]
		fmt.Fprintf(&b, "# TYPE %s histogram\n", e.name)
		cum := uint64(0)
		for i, bound := range defaultBuckets {
			cum += e.hist.counts[i]
			labels := withLabel(e.labels, "le", formatFloat(bound))
			fmt.Fprintf(&b, "%s_bucket{%s} %d\n", e.name, labelString(labels), cum)
		}
		infLabels := withLabel(e.labels, "le", "+Inf")
		fmt.Fprintf(&b, "%s_bucket{%s} %d\n", e.name, labelString(infLabels), e.hist.count)
		fmt.Fprintf(&b, "%s_sum{%s} %s\n", e.name, labelString(e.labels), formatFloat(e.hist.sum))
		fmt.Fprintf(&b, "%s_count{%s} %d\n", e.name, labelString(e.labels), e.hist.count)
	}

	// Счётчики, гейджи и коллекторы — одним отсортированным списком.
	scalars := make([]valueEntry, 0, len(r.counters)+len(r.gauges))
	for _, e := range r.counters {
		scalars = append(scalars, *e)
	}
	for _, e := range r.gauges {
		scalars = append(scalars, *e)
	}
	for _, fn := range r.collectors {
		for _, s := range fn() {
			scalars = append(scalars, valueEntry{name: s.Name, labels: copyLabels(s.Labels), value: s.Value})
		}
	}
	sort.Slice(stableSlice(scalars), func(i, j int) bool {
		if scalars[i].name != scalars[j].name {
			return scalars[i].name < scalars[j].name
		}
		return metricKey(scalars[i].name, scalars[i].labels) < metricKey(scalars[j].name, scalars[j].labels)
	})
	for _, s := range stableSlice(scalars) {
		if len(s.labels) == 0 {
			fmt.Fprintf(&b, "%s %s\n", s.name, formatFloat(s.value))
			continue
		}
		fmt.Fprintf(&b, "%s{%s} %s\n", s.name, labelString(s.labels), formatFloat(s.value))
	}

	return []byte(b.String())
}

// --- Пакетные хелперы над Default ---------------------------------------------

// ObserveOp регистрирует длительность именованной операции (метка op).
func ObserveOp(op string, d time.Duration) {
	Default.Observe("workplace_op_duration_seconds", map[string]string{"op": op}, d)
}

// IncErrors увеличивает счётчик ошибок операции: метки op — операция,
// kind — класс ошибки (timeout/network/api/not_found/exec/…).
func IncErrors(op, kind string) {
	Default.IncCounter("workplace_errors_total", map[string]string{"op": op, "kind": kind}, 1)
}

// --- Вспомогательное -----------------------------------------------------------

// metricKey — детерминированный ключ серии: имя + отсортированные метки.
func metricKey(name string, labels map[string]string) string {
	if len(labels) == 0 {
		return name
	}
	return name + "{" + labelString(labels) + "}"
}

// labelString рендерит метки в порядке имён: k="v",…
func labelString(labels map[string]string) string {
	names := make([]string, 0, len(labels))
	for k := range labels {
		names = append(names, k)
	}
	sort.Strings(names)
	var b strings.Builder
	for i, k := range names {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(k)
		b.WriteString(`="`)
		b.WriteString(escapeLabel(labels[k]))
		b.WriteByte('"')
	}
	return b.String()
}

// escapeLabel экранирует значения меток по спецификации Prometheus.
func escapeLabel(v string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(v)
}

func withLabel(labels map[string]string, k, v string) map[string]string {
	out := make(map[string]string, len(labels)+1)
	for key, val := range labels {
		out[key] = val
	}
	out[k] = v
	return out
}

func copyLabels(labels map[string]string) map[string]string {
	if len(labels) == 0 {
		return nil
	}
	out := make(map[string]string, len(labels))
	for k, v := range labels {
		out[k] = v
	}
	return out
}

func formatFloat(v float64) string { return strconv.FormatFloat(v, 'g', -1, 64) }

// stableSlice — копия среза (сортировка на месте не нужна снаружи).
func stableSlice(in []valueEntry) []valueEntry {
	out := make([]valueEntry, len(in))
	copy(out, in)
	return out
}

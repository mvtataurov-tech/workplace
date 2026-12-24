package domain

import (
	"fmt"
	"sort"
	"strings"
)

// TaskStatus — статус задачи таск-трекера (Feature / Story).
// Отличается от Status артефактов: у задач свой жизненный цикл.
type TaskStatus string

const (
	TaskDraft      TaskStatus = "draft"       // черновик (серый)
	TaskInProgress TaskStatus = "in_progress" // в работе (жёлтый)
	TaskDone       TaskStatus = "done"        // выполнено (зелёный)
)

// AllTaskStatuses — все допустимые статусы задач.
var AllTaskStatuses = []TaskStatus{TaskDraft, TaskInProgress, TaskDone}

// IsValidTaskStatus проверяет, известен ли статус задачи.
func IsValidTaskStatus(s TaskStatus) bool {
	for _, v := range AllTaskStatuses {
		if s == v {
			return true
		}
	}
	return false
}

// ParseTaskStatus разбирает статус из строки (регистронезависимо;
// «in-progress» и «in progress» считаются синонимами in_progress).
func ParseTaskStatus(s string) (TaskStatus, error) {
	norm := strings.ToLower(strings.TrimSpace(s))
	norm = strings.NewReplacer("-", "_", " ", "_").Replace(norm)
	if st := TaskStatus(norm); IsValidTaskStatus(st) {
		return st, nil
	}
	return "", fmt.Errorf("domain: неизвестный статус задачи %q (draft, in_progress, done)", s)
}

// Priority — приоритет задачи.
type Priority string

const (
	PriorityLow    Priority = "low"
	PriorityMedium Priority = "medium"
	PriorityHigh   Priority = "high"
)

// IsValidPriority проверяет приоритет (пустой считается допустимым —
// при сохранении подставляется medium).
func IsValidPriority(p Priority) bool {
	switch p {
	case "", PriorityLow, PriorityMedium, PriorityHigh:
		return true
	}
	return false
}

// BranchPrefix — префикс git-веток историй.
const BranchPrefix = "feature/"

// BranchForStory возвращает имя feature-ветки для истории.
func BranchForStory(storyID string) string { return BranchPrefix + storyID }

// Feature — функция продукта; дочерний узел эпика.
type Feature struct {
	ID       string     // идентификатор (feature_auth)
	ParentID string     // ID эпика (epic_001)
	Title    string     // заголовок
	Status   TaskStatus // собственный статус (если историй нет)
	Priority Priority   // приоритет
	Content  string     // описание в Markdown
}

// Validate проверяет обязательные поля Feature.
func (f *Feature) Validate() error {
	if f == nil {
		return fmt.Errorf("domain: feature: nil")
	}
	if f.ID == "" {
		return fmt.Errorf("domain: feature: пустой ID")
	}
	if f.Title == "" {
		return fmt.Errorf("domain: feature %q: пустой заголовок", f.ID)
	}
	if f.Status != "" && !IsValidTaskStatus(f.Status) {
		return fmt.Errorf("domain: feature %q: неизвестный статус %q", f.ID, f.Status)
	}
	if !IsValidPriority(f.Priority) {
		return fmt.Errorf("domain: feature %q: неизвестный приоритет %q", f.ID, f.Priority)
	}
	return nil
}

// Story — пользовательская история; дочерний узел Feature.
type Story struct {
	ID       string     // идентификатор (story_login)
	ParentID string     // ID фичи (feature_auth)
	Title    string     // заголовок
	Status   TaskStatus // draft / in_progress / done
	Priority Priority   // приоритет
	Branch   string     // git-ветка истории (feature/story_login)
	PRURL    string     // ссылка на pull request, пусто — нет
	PRNumber int        // номер pull request (0 — нет)
	Content  string     // описание в Markdown

	ExternalID  string // ключ задачи во внешней системе (WP-42), пусто — нет связи
	ExternalURL string // ссылка на задачу во внешней системе
}

// Validate проверяет обязательные поля Story.
func (s *Story) Validate() error {
	if s == nil {
		return fmt.Errorf("domain: story: nil")
	}
	if s.ID == "" {
		return fmt.Errorf("domain: story: пустой ID")
	}
	if s.ParentID == "" {
		return fmt.Errorf("domain: story %q: не указана родительская фича", s.ID)
	}
	if s.Title == "" {
		return fmt.Errorf("domain: story %q: пустой заголовок", s.ID)
	}
	if s.Status != "" && !IsValidTaskStatus(s.Status) {
		return fmt.Errorf("domain: story %q: неизвестный статус %q", s.ID, s.Status)
	}
	if !IsValidPriority(s.Priority) {
		return fmt.Errorf("domain: story %q: неизвестный приоритет %q", s.ID, s.Priority)
	}
	return nil
}

// FeatureNode — фича вместе с её историями (узел дерева).
type FeatureNode struct {
	Feature
	Stories []*Story
}

// EffectiveStatus — статус фичи для отображения: если есть истории,
// он выводится из них (все done → done; есть работа → in_progress;
// иначе draft), иначе берётся собственный.
func (n *FeatureNode) EffectiveStatus() TaskStatus {
	if len(n.Stories) == 0 {
		if n.Status == "" {
			return TaskDraft
		}
		return n.Status
	}
	done, active := 0, 0
	for _, s := range n.Stories {
		switch s.Status {
		case TaskDone:
			done++
		case TaskInProgress:
			active++
		}
	}
	switch {
	case done == len(n.Stories):
		return TaskDone
	case done+active > 0:
		return TaskInProgress
	}
	return TaskDraft
}

// TaskTree — дерево задач: Epic → Features → Stories.
type TaskTree struct {
	EpicID    string
	EpicTitle string
	Features  []*FeatureNode
}

// BuildTaskTree собирает дерево. Фичи и истории сортируются по ID;
// истории с неизвестным родителем возвращаются вторым значением
// (сироты), чтобы вызывающий мог их показать или залогировать.
func BuildTaskTree(epicID, epicTitle string, features []*Feature, stories []*Story) (*TaskTree, []*Story) {
	tree := &TaskTree{EpicID: epicID, EpicTitle: epicTitle}
	index := make(map[string]*FeatureNode, len(features))

	for _, f := range features {
		node := &FeatureNode{Feature: *f}
		tree.Features = append(tree.Features, node)
		index[f.ID] = node
	}
	sort.SliceStable(tree.Features, func(i, j int) bool { return tree.Features[i].ID < tree.Features[j].ID })

	var orphans []*Story
	for _, s := range stories {
		if node, ok := index[s.ParentID]; ok {
			node.Stories = append(node.Stories, s)
		} else {
			orphans = append(orphans, s)
		}
	}
	for _, n := range tree.Features {
		sort.SliceStable(n.Stories, func(i, j int) bool { return n.Stories[i].ID < n.Stories[j].ID })
	}
	return tree, orphans
}

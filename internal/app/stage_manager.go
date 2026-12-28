// Package app содержит прикладной слой приложения workplace:
// Stage Manager — логику переходов между этапами разработки
// и утверждения этапов (интеграция Artifact Store + Git Manager).
package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"sync"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// DefaultArtifactsDir — папка с артефактами по умолчанию
// (используется для путей файлов в git-коммите).
const DefaultArtifactsDir = ".workplace"

// artifactStorer — необходимый StageManager набор методов ArtifactStore.
// storage.FileStore его удовлетворяет структурно.
type artifactStorer interface {
	UpdateStatus(id string, status domain.Status) error
	ListByStage(stage domain.Stage) ([]*domain.Artifact, error)
}

// gitCommitter — необходимый StageManager набор методов GitProvider.
// git.GitManager его удовлетворяет структурно.
type gitCommitter interface {
	Commit(message string, files []string) error
}

// validationArtifact — компактное представление артефакта для промпта
// ИИ-валидатора (без статусов и служебных полей).
type validationArtifact struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Type    string `json:"type"`
	Content string `json:"content"`
}

// StageManager управляет этапами жизненного цикла:
//
//	Epic → Requirements → Architecture → Features → Stories → Implementation → Build
//
// Статусы этапов: Draft → Review → Approved. Переход на следующий этап
// возможен только когда текущий Approved; при утверждении этапа его
// артефакты помечаются Approved в хранилище и фиксируются git-коммитом.
//
// Если задан StageValidator (SetStageValidator), утверждение ТЕКУЩЕГО
// этапа сначала проходит ИИ-валидацию: при StagePassed == false Transition
// возвращает ValidationFailedError (errors.Is → ErrValidationFailed) до
// любых побочных эффектов, а TUI показывает FeedbackForUser.
//
// Утверждение устойчиво к сбоям: статус этапа откатывается в памяти, а
// артефакты, уже переведённые в Approved, возвращаются к прежнему статусу
// (best-effort откат — см. approveStage). Между валидацией и коммитом
// состояние артефактов перепроверяется по хэшу (TOCTOU-защита).
type StageManager struct {
	mu           sync.RWMutex // защищает current и statuses (менеджер используют TUI и веб)
	store        artifactStorer
	git          gitCommitter
	current      domain.Stage                                           // текущий этап
	statuses     map[domain.Stage]domain.Status                         // статусы всех этапов
	artifactsDir string                                                 // папка артефактов (для git)
	approvalHook func(stage domain.Stage, artifacts []*domain.Artifact) // см. SetApprovalHook

	validator      StageValidator                // ИИ-валидация перед утверждением; nil — отключена
	lastValidation *domain.StageValidationResult // вердикт последней успешной валидации (для UI)
}

// NewStageManager создаёт Stage Manager: все этапы начинаются со статуса Draft,
// текущий — первый (Epic).
func NewStageManager(store artifactStorer, git gitCommitter) *StageManager {
	m := &StageManager{
		store:        store,
		git:          git,
		current:      domain.AllStages[0],
		statuses:     make(map[domain.Stage]domain.Status, len(domain.AllStages)),
		artifactsDir: DefaultArtifactsDir,
	}
	for _, stage := range domain.AllStages {
		m.statuses[stage] = domain.Draft
	}
	return m
}

// SetApprovalHook задаёт обработчик, который вызывается при утверждении
// этапа после смены статусов артефактов и до git-коммита — он может
// дополнить артефакты (например, ссылкой на задачу Jira), и изменения
// попадут в тот же коммит. Обработчик не возвращает ошибку: сбой внешней
// системы не должен блокировать утверждение; он обрабатывает его сам.
// Вызывается под блокировкой менеджера — обработчик не должен обращаться
// к менеджеру.
func (m *StageManager) SetApprovalHook(h func(stage domain.Stage, artifacts []*domain.Artifact)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.approvalHook = h
}

// SetStageValidator задаёт ИИ-валидатор этапов. Если задан, утверждение
// текущего этапа (Transition(stage, Approved)) сначала вызывает ValidateStage:
//
//   - StagePassed == false → ValidationFailedError (errors.Is →
//     ErrValidationFailed); TUI перехватывает ошибку и показывает
//     FeedbackForUser из вердикта;
//   - сбой самого валидатора (LLM/парсинг) тоже блокирует утверждение
//     (fail-closed): этап не остаётся «утверждённым» без подтверждения.
func (m *StageManager) SetStageValidator(v StageValidator) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.validator = v
}

// LastValidation возвращает вердикт последней успешной валидации этапа
// (nil, если валидаций ещё не было). Удобно для отображения в TUI/вебе.
func (m *StageManager) LastValidation() *domain.StageValidationResult {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.lastValidation
}

// ValidateCurrent выполняет ИИ-валидацию ТЕКУЩЕГО этапа без утверждения:
// тот же валидатор и те же входные данные, что и при Transition(stage, Approved),
// но без побочных эффектов (статусы, git-коммит и продвижение не меняются).
// Используется командой /validate в TUI: пользователь исправил замечания ИИ
// — можно перепроверить этап до попытки утверждения.
//
// Ошибка возвращается, если валидатор не задан либо сбой на стороне LLM/парсинга;
// непройденная валидация — это успешный вызов с result.StagePassed == false.
func (m *StageManager) ValidateCurrent(ctx context.Context) (*domain.StageValidationResult, error) {
	m.mu.RLock()
	v, current := m.validator, m.current
	m.mu.RUnlock()

	if v == nil {
		return nil, errors.New("app: ИИ-валидатор этапов не задан")
	}

	_, stateJSON, requirements, err := m.validationInputs(current)
	if err != nil {
		return nil, err
	}

	result, err := v.ValidateStage(ctx, current, stateJSON, requirements)
	if err != nil {
		return nil, fmt.Errorf("app: ИИ-валидация этапа %q: %w", current, err)
	}
	return result, nil
}

// SetArtifactsDir задаёт папку с артефактами (пути файлов для git-коммита).
func (m *StageManager) SetArtifactsDir(dir string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if dir != "" {
		m.artifactsDir = dir
	}
}

// GetCurrentStage возвращает текущий этап.
func (m *StageManager) GetCurrentStage() domain.Stage {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.current
}

// GetStageStatus возвращает статус этапа (Draft по умолчанию).
func (m *StageManager) GetStageStatus(stage domain.Stage) domain.Status {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.stageStatus(stage)
}

// stageStatus — GetStageStatus без блокировки (вызывается под m.mu).
func (m *StageManager) stageStatus(stage domain.Stage) domain.Status {
	if s, ok := m.statuses[stage]; ok {
		return s
	}
	return domain.Draft
}

// Statuses возвращает статусы всех этапов в порядке AllStages —
// удобно для отрисовки сайдбара.
func (m *StageManager) Statuses() []domain.Status {
	m.mu.RLock()
	defer m.mu.RUnlock()
	result := make([]domain.Status, 0, len(domain.AllStages))
	for _, stage := range domain.AllStages {
		result = append(result, m.stageStatus(stage))
	}
	return result
}

// CanTransition проверяет возможность структурного перехода между этапами:
//
//   - этапы должны быть соседними (пропустить этап нельзя);
//   - прямой переход разрешён только если исходный этап Approved;
//   - обратный переход (возврат к предыдущему) разрешён всегда.
func (m *StageManager) CanTransition(from, to domain.Stage) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	fi, ti := stageIndex(from), stageIndex(to)
	if fi < 0 || ti < 0 {
		return false // неизвестный этап
	}

	diff := ti - fi
	if diff != 1 && diff != -1 {
		return false // пропуск этапа — запрещён
	}

	// Прямой переход — только с утверждённого этапа.
	if diff == 1 && m.stageStatus(from) != domain.Approved {
		return false
	}
	return true
}

// Transition устанавливает статус этапа. Если утверждается (Approved)
// ТЕКУЩИЙ этап:
//
//  0. При заданном StageValidator этап сначала проходит ИИ-валидацию;
//     не пройден — ValidationFailedError (до любых побочных эффектов).
//     Запоминается fingerprint состояния артефактов на момент валидации.
//     0a. TOCTOU-проверка: под блокировкой m.mu состояние артефактов этапа
//     перечитывается и сравнивается с fingerprint — если артефакты
//     изменились после валидации, утверждение блокируется до повторной
//     валидации (окно между валидацией и коммитом закрыто).
//  1. Все артефакты этапа помечаются Approved в ArtifactStore.
//  2. Делается git-коммит «Approve <stage>» с файлами артефактов.
//  3. Текущий этап переключается на следующий (последний остаётся).
//
// При сбое хранилища или git статус этапа откатывается к прежнему, а
// артефакты, уже переведённые в Approved, возвращаются к предыдущему
// статусу через UpdateStatus (best-effort откат — ArtifactStore не
// поддерживает транзакции; подробности и limitation — в approveStage).
func (m *StageManager) Transition(stage domain.Stage, status domain.Status) error {
	if stageIndex(stage) < 0 {
		return fmt.Errorf("app: неизвестный этап %q", stage)
	}
	if !domain.IsValidStatus(status) {
		return fmt.Errorf("app: неизвестный статус этапа %q", status)
	}

	// 0. ИИ-валидация перед утверждением текущего этапа. Вызывается до
	// захвата мьютекса: запрос к LLM долгий, а валидатор не трогает
	// состояние менеджера. Возвращает fingerprint состояния артефактов на
	// момент валидации ("", если валидация не выполнялась).
	fingerprint, err := m.validateForApproval(stage, status)
	if err != nil {
		return err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	// 0a. TOCTOU (Time-of-Check to Time-of-Use): валидация прошла до
	// захвата мьютекса — артефакты могли быть изменены (TUI, веб или
	// внешний процесс напрямую через хранилище). Перечитываем состояние
	// этапа под блокировкой непосредственно перед утверждением и сверяем
	// с fingerprint: не совпал — данные устарели, утверждаем только после
	// повторной валидации.
	if fingerprint != "" && status == domain.Approved && stage == m.current {
		fresh, ferr := m.store.ListByStage(stage)
		if ferr != nil {
			return fmt.Errorf("app: чтение артефактов этапа %q для проверки актуальности: %w", stage, ferr)
		}
		if got := artifactsFingerprint(fresh); got != fingerprint {
			return fmt.Errorf("app: состояние этапа %q изменилось с момента валидации; повторите валидацию (/validate)", stage)
		}
	}

	previous := m.stageStatus(stage)
	m.statuses[stage] = status

	// Утверждение текущего этапа — коммит и продвижение вперёд.
	if status == domain.Approved && stage == m.current {
		if err := m.approveStage(stage); err != nil {
			m.statuses[stage] = previous // откат: этап не утверждён
			return err
		}
	}
	return nil
}

// validateForApproval — ИИ-валидация этапа перед его утверждением.
// Срабатывает только когда задан валидатор и утверждается ТЕКУЩИЙ этап
// (именно такой Transition имеет побочные эффекты). Возвращает
// ValidationFailedError при StagePassed == false; сбой самого валидатора
// блокирует утверждение (fail-closed).
//
// Второй возвращаемый результат — fingerprint состояния артефактов этапа
// на момент валидации: Transition сверяет его под m.mu.Lock() перед
// approveStage (TOCTOU-проверка). Пустая строка означает, что валидация
// не выполнялась и проверка не нужна.
func (m *StageManager) validateForApproval(stage domain.Stage, status domain.Status) (string, error) {
	m.mu.RLock()
	v, current := m.validator, m.current
	m.mu.RUnlock()

	if v == nil || status != domain.Approved || stage != current {
		return "", nil // валидация не нужна
	}

	artifacts, stateJSON, requirements, err := m.validationInputs(stage)
	if err != nil {
		return "", err
	}

	result, err := v.ValidateStage(context.Background(), stage, stateJSON, requirements)
	if err != nil {
		return "", fmt.Errorf("app: ИИ-валидация этапа %q: %w", stage, err)
	}
	if result == nil || !result.StagePassed {
		return "", &ValidationFailedError{Stage: stage, Result: result}
	}

	m.mu.Lock()
	m.lastValidation = result
	m.mu.Unlock()

	// Fingerprint фиксирует состояние, которое подтвердила валидация.
	return artifactsFingerprint(artifacts), nil
}

// validationInputs собирает входные данные валидатора: компактный JSON
// артефактов этапа и текст требований проекта (может быть пустым).
// Первый результат — прочитанные артефакты этапа (нужны для вычисления
// fingerprint TOCTOU-проверки в validateForApproval).
func (m *StageManager) validationInputs(stage domain.Stage) (artifacts []*domain.Artifact, stateJSON, requirements string, err error) {
	artifacts, err = m.store.ListByStage(stage)
	if err != nil {
		return nil, "", "", fmt.Errorf("app: чтение артефактов этапа %q для валидации: %w", stage, err)
	}

	items := make([]validationArtifact, 0, len(artifacts))
	for _, a := range artifacts {
		items = append(items, validationArtifact{
			ID:      a.ID,
			Title:   a.Title,
			Type:    string(a.Type),
			Content: a.Content,
		})
	}
	raw, err := json.Marshal(items)
	if err != nil {
		return nil, "", "", fmt.Errorf("app: сериализация состояния этапа %q: %w", stage, err)
	}

	// Требования проекта — для сравнения «требования ↔ состояние этапа».
	// Ошибка чтения не блокирует валидацию: requirements может быть пустым.
	if list, lerr := m.store.ListByStage(domain.StageRequirements); lerr == nil && len(list) > 0 {
		requirements = joinArtifactContents(list)
	}
	return artifacts, string(raw), requirements, nil
}

// artifactChange — запись об успешно применённой смене статуса артефакта
// при утверждении этапа (нужна для отката).
type artifactChange struct {
	id       string
	previous domain.Status
}

// approveStage выполняет побочные эффекты утверждения этапа:
// статусы артефактов в хранилище, git-коммит и переход на следующий этап.
// Вызывается под m.mu.Lock().
//
// Откат (rollback): ArtifactStore не поддерживает транзакции — утверждение
// это последовательность независимых UpdateStatus. Если UpdateStatus падает
// на середине списка или git-коммит не удался, артефакты, уже переведённые
// в Approved, возвращаются к прежнему статусу (rollbackArtifacts), а ошибки
// самого отката джойнятся (errors.Join) к основной ошибке.
//
// Limitation: хранилище без транзакций, поэтому откат best-effort — если
// UpdateStatus отката тоже упадёт, согласованность не гарантируется (ошибка
// попадёт в результат и будет видна вызывающей стороне). Окно уязвимости
// минимизировано: все записи выполняются под m.mu.Lock(), а откат запускается
// сразу же при первой ошибке, до любых дальнейших побочных эффектов.
func (m *StageManager) approveStage(stage domain.Stage) error {
	// 1. Утверждаем все артефакты этапа в хранилище.
	artifacts, err := m.store.ListByStage(stage)
	if err != nil {
		return fmt.Errorf("app: чтение артефактов этапа %q: %w", stage, err)
	}

	// changed — артефакты, уже переведённые в Approved: при сбое на
	// последующих шагах им возвращается прежний статус.
	changed := make([]artifactChange, 0, len(artifacts))

	files := make([]string, 0, len(artifacts))
	for _, a := range artifacts {
		if err := m.store.UpdateStatus(a.ID, domain.Approved); err != nil {
			return errors.Join(
				fmt.Errorf("app: утверждение артефакта %q: %w", a.ID, err),
				m.rollbackArtifacts(changed),
			)
		}
		changed = append(changed, artifactChange{id: a.ID, previous: a.Status})
		// Путь к файлу артефакта для git-коммита.
		files = append(files, filepath.Join(m.artifactsDir, a.ID+".md"))
	}

	if m.approvalHook != nil {
		m.approvalHook(stage, artifacts)
	}

	// 2. Git-коммит «Approve <stage>» с файлами артефактов.
	message := fmt.Sprintf("Approve %s", stage)
	// «Нечего коммитить» — не сбой: этап без артефактов или с уже
	// зафиксированными файлами утверждается без нового коммита.
	if err := m.git.Commit(message, files); err != nil && !errors.Is(err, domain.ErrNothingToCommit) {
		// Коммита нет — этап не утверждён: откатываем статусы артефактов,
		// иначе в хранилище останутся Approved без коммита и без продвижения.
		return errors.Join(
			fmt.Errorf("app: git commit %q: %w", message, err),
			m.rollbackArtifacts(changed),
		)
	}

	// 3. Продвигаемся на следующий этап (последний остаётся текущим).
	if idx := stageIndex(stage); idx < len(domain.AllStages)-1 {
		m.current = domain.AllStages[idx+1]
	}
	return nil
}

// rollbackArtifacts возвращает артефактам, уже переведённым в Approved,
// их прежние статусы (best-effort откат утверждения этапа; см. approveStage).
// Ошибки отдельных откатов собираются и возвращаются — вызывающая сторона
// джоинит их к основной ошибке через errors.Join.
func (m *StageManager) rollbackArtifacts(changed []artifactChange) error {
	var errs []error
	for _, c := range changed {
		if err := m.store.UpdateStatus(c.id, c.previous); err != nil {
			errs = append(errs, fmt.Errorf("app: откат артефакта %q (статус %q): %w", c.id, c.previous, err))
		}
	}
	return errors.Join(errs...)
}

// artifactsFingerprint строит детерминированный хэш состояния списка
// артефактов этапа (ID + статус + заголовок + содержимое каждого,
// порядок не важен). Используется для TOCTOU-проверки между ИИ-валидацией
// и коммитом утверждения: Transition сверяет fingerprint под m.mu.Lock().
func artifactsFingerprint(artifacts []*domain.Artifact) string {
	sorted := make([]*domain.Artifact, len(artifacts))
	copy(sorted, artifacts)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })

	h := sha256.New()
	for _, a := range sorted {
		fmt.Fprintf(h, "%s\x1f%s\x1f%s\x1f%d\x1f", a.ID, a.Status, a.Title, len(a.Content))
		_, _ = h.Write([]byte(a.Content))
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// stageIndex возвращает индекс этапа в AllStages (-1, если неизвестен).
func stageIndex(s domain.Stage) int {
	for i, stage := range domain.AllStages {
		if stage == s {
			return i
		}
	}
	return -1
}

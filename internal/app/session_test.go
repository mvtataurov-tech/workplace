package app

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

func TestSessionManagerGetOrCreate(t *testing.T) {
	m := NewSessionManager(SessionOptions{})

	sess, created := m.GetOrCreate("aaaaaaaa11111111")
	if !created {
		t.Fatal("первый GetOrCreate должен создавать сессию")
	}
	if sess.ID != "aaaaaaaa11111111" {
		t.Fatalf("ID: got %q", sess.ID)
	}
	if sess.CurrentStage != domain.AllStages[0] {
		t.Fatalf("начальный этап: got %q, want %q", sess.CurrentStage, domain.AllStages[0])
	}
	for _, st := range domain.AllStages {
		if sess.StageStatuses[st] != domain.Draft {
			t.Fatalf("статус этапа %q: got %q, want draft", st, sess.StageStatuses[st])
		}
	}
	if sess.Build.Status != BuildIdle {
		t.Fatalf("начальный статус сборки: got %q", sess.Build.Status)
	}

	_, created = m.GetOrCreate("aaaaaaaa11111111")
	if created {
		t.Fatal("повторный GetOrCreate не должен создавать сессию")
	}
}

func TestSessionManagerStageAndBuildState(t *testing.T) {
	m := NewSessionManager(SessionOptions{})
	const id = "bbbbbbbb22222222"
	m.GetOrCreate(id)

	m.SetStageStatus(id, domain.StageEpic, domain.Approved)
	m.SetCurrentStage(id, domain.StageRequirements)
	m.SetActiveTask(id, "story_login")
	m.SetBuildState(id, BuildState{Status: BuildRunning, Command: "make build", OpID: "op1"})

	sess, ok := m.Snapshot(id)
	if !ok {
		t.Fatal("сессия не найдена")
	}
	if sess.CurrentStage != domain.StageRequirements {
		t.Fatalf("этап: got %q", sess.CurrentStage)
	}
	if sess.StageStatuses[domain.StageEpic] != domain.Approved {
		t.Fatalf("статус epic: got %q", sess.StageStatuses[domain.StageEpic])
	}
	if sess.ActiveTaskID != "story_login" {
		t.Fatalf("активная задача: got %q", sess.ActiveTaskID)
	}
	if sess.Build.Status != BuildRunning || sess.Build.OpID != "op1" {
		t.Fatalf("сборка: %+v", sess.Build)
	}

	// Неизвестный этап игнорируется.
	m.SetCurrentStage(id, "nope")
	sess, _ = m.Snapshot(id)
	if sess.CurrentStage != domain.StageRequirements {
		t.Fatalf("неизвестный этап не должен менять состояние: got %q", sess.CurrentStage)
	}
}

func TestSessionManagerChatTrim(t *testing.T) {
	m := NewSessionManager(SessionOptions{})
	const id = "cccccccc33333333"
	m.GetOrCreate(id)

	for i := 0; i < MaxChatMessages+50; i++ {
		role := "assistant"
		if i%2 == 0 {
			role = "user"
		}
		m.AppendChat(id, Message{Role: role, Content: string(rune('a' + i%26))})
	}

	sess, _ := m.Snapshot(id)
	if len(sess.Chat) != MaxChatMessages {
		t.Fatalf("длина чата: got %d, want %d", len(sess.Chat), MaxChatMessages)
	}
	if sess.Chat[0].Role != "user" {
		t.Fatal("история должна начинаться с вопроса пользователя")
	}

	// SetChatAll зеркалит историю во все сессии.
	m2 := NewSessionManager(SessionOptions{})
	m2.GetOrCreate(id)
	m2.SetChatAll([]Message{{Role: "user", Content: "привет"}})
	sess, _ = m2.Snapshot(id)
	if len(sess.Chat) != 1 || sess.Chat[0].Content != "привет" {
		t.Fatalf("SetChatAll: %+v", sess.Chat)
	}
}

func TestSessionManagerCleanup(t *testing.T) {
	base := time.Now()
	clock := base
	m := NewSessionManager(SessionOptions{
		TTL: 30 * time.Minute,
		Now: func() time.Time { return clock },
	})
	m.GetOrCreate("dddddddd44444444") // активность в base
	clock = base.Add(10 * time.Minute)
	m.GetOrCreate("eeeeeeee55555555") // активность в base+10m

	// base + 35 минут: первая сессия просрочена, вторая — нет.
	clock = base.Add(35 * time.Minute)
	removed := m.Cleanup()
	if len(removed) != 1 || removed[0] != "dddddddd44444444" {
		t.Fatalf("удалены: %v", removed)
	}
	if _, ok := m.Snapshot("eeeeeeee55555555"); !ok {
		t.Fatal("свежая сессия должна остаться")
	}

	// Touch продлевает жизнь.
	m.Touch("eeeeeeee55555555")
	clock = base.Add(70 * time.Minute)
	removed = m.Cleanup()
	if len(removed) != 1 || removed[0] != "eeeeeeee55555555" {
		t.Fatalf("после Touch и TTL: %v", removed)
	}
}

func TestSessionManagerPersistenceRoundTrip(t *testing.T) {
	dir := t.TempDir()

	m1 := NewSessionManager(SessionOptions{PersistDir: dir})
	const id = "ffffffff66666666"
	m1.GetOrCreate(id)
	m1.SetStageStatus(id, domain.StageEpic, domain.Approved)
	m1.SetCurrentStage(id, domain.StageRequirements)
	m1.AppendChat(id, Message{Role: "user", Content: "вопрос"})
	m1.SetBuildState(id, BuildState{Status: BuildDone, Command: "go build ./..."})

	// Файл снапшота создан.
	if _, err := os.Stat(filepath.Join(dir, id+".json")); err != nil {
		t.Fatalf("файл сессии не записан: %v", err)
	}

	// Восстановление после «перезапуска».
	m2 := NewSessionManager(SessionOptions{PersistDir: dir})
	sess, ok := m2.Snapshot(id)
	if !ok {
		t.Fatal("сессия не восстановлена")
	}
	if sess.CurrentStage != domain.StageRequirements {
		t.Fatalf("этап: got %q", sess.CurrentStage)
	}
	if sess.StageStatuses[domain.StageEpic] != domain.Approved {
		t.Fatalf("статус epic: got %q", sess.StageStatuses[domain.StageEpic])
	}
	if len(sess.Chat) != 1 || sess.Chat[0].Content != "вопрос" {
		t.Fatalf("чат: %+v", sess.Chat)
	}
	if sess.Build.Status != BuildDone {
		t.Fatalf("сборка: %+v", sess.Build)
	}

	// Delete удаляет и файл.
	m2.Delete(id)
	if _, err := os.Stat(filepath.Join(dir, id+".json")); !os.IsNotExist(err) {
		t.Fatalf("файл сессии не удалён: %v", err)
	}
}

func TestSessionManagerRestoreSkipsGarbage(t *testing.T) {
	dir := t.TempDir()
	// Мусор рядом с валидным снапшотом.
	_ = os.WriteFile(filepath.Join(dir, "../evil.json"), []byte("{}"), 0o600)
	_ = os.MkdirAll(dir, 0o755)
	_ = os.WriteFile(filepath.Join(dir, "not-hex-id.json"), []byte(`{"version":1,"session":{"id":"x"}}`), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "broken.json"), []byte("{{{"), 0o600)

	m := NewSessionManager(SessionOptions{PersistDir: dir})
	if got := len(m.All()); got != 0 {
		t.Fatalf("мусорные файлы не должны восстанавливаться: %d сессий", got)
	}
}

func TestSessionManagerConcurrentAccess(t *testing.T) {
	m := NewSessionManager(SessionOptions{})
	const id = "abababab12121212"
	m.GetOrCreate(id)

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				m.GetOrCreate(id)
				m.Touch(id)
				m.AppendChat(id, Message{Role: "user", Content: "x"})
				m.SetBuildState(id, BuildState{Status: BuildRunning})
				m.Snapshot(id)
				if j%25 == 0 {
					m.Cleanup()
				}
			}
		}(i)
	}
	wg.Wait() // запускать с -race
}

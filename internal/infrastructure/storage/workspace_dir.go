package storage

// SetDir и TaskStore.SetDir — перепривязка хранилищ к другому каталогу при
// переключении воркспейса (app.WorkspaceManager.SwitchWorkspace). Инстансы
// FileStore/TaskStore остаются теми же object'ами, на которые ссылаются
// StageManager и TaskService, поэтому перепривязка пути внутри хранилища
// переключает всё приложение без пересоздания связки сервисов.
//
// Вызывать, когда операции записи/чтения через хранилище не идут: менеджер
// воркспейсов отменяет фоновые задачи и ждёт их завершения до перепривязки,
// а前台 запросы коротки. Пустой каталог — DefaultDir (.workplace).

// SetDir переключает FileStore на другую папку артефактов и сбрасывает
// in-memory индекс: записи индекса привязаны к stat-отпечаткам файлов
// старого каталога и не должны обслуживать новый.
func (s *FileStore) SetDir(dir string) {
	if dir == "" {
		dir = DefaultDir
	}
	s.dir = dir
	s.index = newArtifactIndex()
}

// SetDir переключает TaskStore на другую папку задач.
func (s *TaskStore) SetDir(dir string) {
	if dir == "" {
		dir = DefaultDir
	}
	s.dir = dir
}

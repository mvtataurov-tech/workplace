package tools

// RootSetter — инструмент с перепривязкой корня проекта. Реализуется
// файловыми инструментами агента; при переключении воркспейса
// (app.WorkspaceManager.SwitchWorkspace) веб-слой вызывает SetRootDir,
// чтобы агент писал/читал файлы нового проекта, а не старого.
type RootSetter interface {
	SetRootDir(dir string)
}

// SetRootDir переключает корень проекта (проверка реализации интерфейса).
func (t *FileReadTool) SetRootDir(dir string) { t.RootDir = dir }

// SetRootDir переключает корень проекта.
func (t *FileWriteTool) SetRootDir(dir string) { t.RootDir = dir }

// SetRootDir переключает корень проекта.
func (t *FileListTool) SetRootDir(dir string) { t.RootDir = dir }

// SetRootDir переключает корень проекта (рабочий каталог grep).
func (t *FileSearchTool) SetRootDir(dir string) { t.RootDir = dir }

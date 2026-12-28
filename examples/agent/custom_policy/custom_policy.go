// Command custom_policy — пример настройки политики безопасности агента
// (AGENT-TEST-05): whitelist shell-команд, blacklist опасных паттернов,
// блокировка путей, лимит токенов сессии и интерактивное подтверждение
// рискованных операций.
//
// Запуск:
//
//	WORKPLACE_LLM_ENDPOINT=http://localhost:1234/v1 \
//	go run ./examples/agent/custom_policy "Выполни git status"
package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/mvtataurov-tech/workplace/internal/app/agent"
	"github.com/mvtataurov-tech/workplace/internal/app/agent/tools"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/shell"
)

func envOr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

// buildPolicy — консервативная политика безопасности:
//   - автоподтверждение только до moderate (запись файлов и коммиты);
//   - shell_exec (high) и mcp_call (critical) — только через пользователя;
//   - whitelist команд: git, go, ls, cat, echo;
//   - blacklist: rm -rf и dd of=/dev/;
//   - лимит 50k токенов на сессию.
func buildPolicy() agent.SecurityPolicy {
	return agent.SecurityPolicy{
		AutoApproveRisk: agent.RiskModerate,
		AllowedCommands: []string{
			`^git(\s|$)`,
			`^go\s+(build|test|vet|fmt)`,
			`^(ls|cat|echo)(\s|$)`,
		},
		BlockedCommands: []string{
			`\brm\s+-[rf]`,
			`\bdd\b.*of=/dev/`,
		},
		BlockedPaths: []string{
			".git",
			".workplace/agent-sessions",
		},
		MaxFileSize:         512 * 1024, // 512 КБ на файл
		MaxShellOutput:      64 * 1024,  // 64 КБ вывод команды
		MaxTokensPerSession: 50_000,
	}
}

// stdinApproval — интерактивное подтверждение в терминале (упрощённый
// аналог TUI-модалки): печатает запрос и читает y/n.
func stdinApproval() agent.ApprovalCallback {
	reader := bufio.NewReader(os.Stdin)
	return func(ctx context.Context, req agent.ApprovalRequest) (bool, error) {
		fmt.Printf("\n⏸ Подтверждение операции:\n  инструмент: %s\n  риск:       %s\n", req.ToolName, req.Risk)
		if req.Reason != "" {
			fmt.Printf("  причина:    %s\n", req.Reason)
		}
		for _, f := range req.FilesAffected {
			fmt.Printf("  файл:       %s\n", f)
		}
		fmt.Print("  Разрешить? [y/n]: ")

		type answer struct {
			line string
			err  error
		}
		ch := make(chan answer, 1)
		go func() {
			line, err := reader.ReadString('\n')
			ch <- answer{line: strings.TrimSpace(strings.ToLower(line)), err: err}
		}()

		select {
		case a := <-ch:
			if a.err != nil {
				return false, a.err
			}
			return a.line == "y" || a.line == "д" || a.line == "yes", nil
		case <-ctx.Done():
			// Таймаут подтверждения (5 минут из Approver).
			return false, ctx.Err()
		}
	}
}

func main() {
	task := "Покажи состояние репозитория командой git status и заверши задачу."
	if len(os.Args) > 1 {
		task = strings.Join(os.Args[1:], " ")
	}

	client := llm.NewLLMClient(llm.Config{
		Endpoint: envOr("WORKPLACE_LLM_ENDPOINT", "http://localhost:1234/v1"),
		APIKey:   envOr("WORKPLACE_LLM_API_KEY", "lm-studio"),
		Model:    envOr("WORKPLACE_LLM_MODEL", "qwen2.5-coder"),
	})

	policy := buildPolicy()
	if err := policy.Compile(); err != nil {
		fmt.Fprintln(os.Stderr, "политика безопасности:", err)
		os.Exit(1)
	}

	runner := shell.NewShellRunner(shell.WithTimeout(time.Minute))
	reg := agent.NewToolRegistry()
	// GitCommitTool (git_commit) добавляется так же: tools.NewGitCommitTool(".", runner, gitManager).
	if err := tools.RegisterAll(reg,
		tools.NewFileWriteTool("."),
		tools.NewFileReadTool("."),
		tools.NewThinkTool(),
		tools.NewGitStatusTool(".", runner),
		tools.NewShellExecTool(".", runner),
	); err != nil {
		fmt.Fprintln(os.Stderr, "реестр инструментов:", err)
		os.Exit(1)
	}

	a := agent.NewAgent(
		agent.AgentConfig{
			Model:         envOr("WORKPLACE_LLM_MODEL", "qwen2.5-coder"),
			MaxIterations: 10,
		},
		agent.AgentDeps{
			LLM:       client,
			Registry:  reg,
			Security:  &policy,                                            // политика из примера
			Approval:  stdinApproval(),                                    // подтверждение рискованных операций
			Usage:     agent.NewUsageGuard(policy.MaxTokensPerSession, 0), // лимит токенов
			SessionID: "example-policy",
		},
	)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	res, err := a.Run(ctx, task)
	if err != nil {
		fmt.Fprintln(os.Stderr, "ошибка:", err)
	}
	if res.UsageLimited {
		fmt.Println("⚠ Сессия остановлена лимитом токенов.")
	}
	fmt.Println("Итог:", res.FinalAnswer)
}

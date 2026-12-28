// AGENT-UI-05: компоненты веб-интерфейса AI-агента (vanilla JS, без сборки).
//
// Подключение: <script src="/agent.js"></script> в index.html; затем
// AgentUI.mount({ chatEl, controlsEl, progressEl, historyEl }) или
// использование компонентов по отдельности. Стриминг — SSE
// GET /api/agent/session/{id}/stream; уведомления — Notification API.
(function () {
  "use strict";

  const API = "/api/agent";

  // --- HTTP-хелперы ---------------------------------------------------------

  async function apiJSON(path, options) {
    const resp = await fetch(API + path, Object.assign({
      headers: { "Content-Type": "application/json" },
    }, options));
    if (!resp.ok) {
      let msg = "HTTP " + resp.status;
      try {
        const body = await resp.json();
        if (body && body.error) msg = body.error;
      } catch (_) { /* тело не JSON */ }
      throw new Error(msg);
    }
    return resp.json();
  }

  function el(tag, className, text) {
    const node = document.createElement(tag);
    if (className) node.className = className;
    if (text !== undefined) node.textContent = text;
    return node;
  }

  // --- AgentProgress ----------------------------------------------------------
  // Прогресс-бар: итерации и токены сессии.
  function AgentProgress(container) {
    const root = el("div", "agent-progress");
    const iterLine = el("div", "agent-progress__iter", "Итерация 0/20");
    const tokenLine = el("div", "agent-progress__tokens", "Токены: 0");
    const bar = el("div", "agent-progress__bar");
    const fill = el("div", "agent-progress__fill");
    bar.appendChild(fill);
    root.append(iterLine, tokenLine, bar);
    container.appendChild(root);

    return {
      update(state) {
        const iter = state.iteration || 0;
        const maxIter = (state.max_iterations) || 20;
        const tokens = state.tokens_used || 0;
        const maxTokens = state.max_tokens || 0;
        iterLine.textContent = "Итерация " + iter + "/" + maxIter;
        tokenLine.textContent = "Токены: " + tokens + (maxTokens ? "/" + maxTokens : "");
        let pct = 0;
        if (maxTokens > 0) pct = Math.min(100, Math.round((tokens / maxTokens) * 100));
        fill.style.width = pct + "%";
      },
    };
  }

  // --- AgentToolOutput ---------------------------------------------------------
  // Вывод инструмента: имя, аргументы (JSON), результат с подсветкой ошибок.
  function AgentToolOutput(evt) {
    const root = el("div", "agent-tool" + (evt.is_error ? " agent-tool--error" : ""));
    const head = el("div", "agent-tool__head",
      "🔧 " + (evt.name || "?") + (evt.duration_ms !== undefined ? " · " + evt.duration_ms + "ms" : ""));
    root.appendChild(head);
    if (evt.args && Object.keys(evt.args).length) {
      const args = el("pre", "agent-tool__args", JSON.stringify(evt.args, null, 2));
      root.appendChild(args);
    }
    if (evt.output !== undefined) {
      const out = el("pre", "agent-tool__output", String(evt.output || ""));
      root.appendChild(out);
    }
    return root;
  }

  // --- AgentChat ----------------------------------------------------------------
  // Чат с агентом: стриминг мыслей и событий инструмента.
  function AgentChat(container) {
    const root = el("div", "agent-chat");
    container.appendChild(root);

    function scrollToEnd() { root.scrollTop = root.scrollHeight; }

    return {
      clear() { root.innerHTML = ""; },
      handleEvent(ev) {
        let node;
        switch (ev.type) {
          case "thought":
            node = el("div", "agent-chat__thought",
              "💭 [" + (ev.data.iteration || 0) + "] " + (ev.data.content || ""));
            break;
          case "tool_call":
            node = AgentToolOutput({ name: ev.data.name, args: ev.data.args });
            node.classList.add("agent-chat__call");
            break;
          case "tool_result":
            node = AgentToolOutput(ev.data);
            break;
          case "approval_required":
            node = el("div", "agent-chat__approval",
              "⏸ Подтверждение: " + ev.data.tool + " · риск: " + ev.data.risk);
            break;
          case "completed":
            node = el("div", "agent-chat__done",
              "✓ " + (ev.data.summary || "Задача выполнена") +
              " · токенов: " + (ev.data.tokens_used || 0));
            break;
          case "error":
            node = el("div", "agent-chat__error", "✗ " + (ev.data.message || "ошибка"));
            break;
          case "cancelled":
            node = el("div", "agent-chat__cancelled", "⏹ Отменено пользователем");
            break;
          case "workspace_accepted":
            node = el("div", "agent-chat__done",
              "✓ Изменения агента приняты (влиты в " + (ev.data.branch || "?") + ")");
            break;
          case "workspace_discarded":
            node = el("div", "agent-chat__cancelled", "✗ Изменения агента отменены");
            break;
          case "workspace_error":
            node = el("div", "agent-chat__error", "⚠ " + (ev.data.message || "ошибка workspace"));
            break;
          default:
            return; // progress и прочие — только для прогресс-бара
        }
        root.appendChild(node);
        scrollToEnd();
      },
    };
  }

  // --- AgentControls ---------------------------------------------------------------
  // Кнопки Start / Stop / Approve / Reject.
  function AgentControls(container, handlers) {
    const startBtn = el("button", "agent-btn agent-btn--start", "▶ Start");
    const stopBtn = el("button", "agent-btn agent-btn--stop", "⏹ Stop");
    const approveBtn = el("button", "agent-btn agent-btn--approve", "✓ Approve");
    const rejectBtn = el("button", "agent-btn agent-btn--reject", "✗ Reject");

    startBtn.addEventListener("click", () => handlers.onStart && handlers.onStart());
    stopBtn.addEventListener("click", () => handlers.onStop && handlers.onStop());
    approveBtn.addEventListener("click", () => handlers.onApprove && handlers.onApprove(true));
    rejectBtn.addEventListener("click", () => handlers.onApprove && handlers.onApprove(false));

    container.append(startBtn, stopBtn, approveBtn, rejectBtn);

    return {
      setRunning(running) {
        startBtn.disabled = running;
        stopBtn.disabled = !running;
      },
      setApproval(pending) {
        approveBtn.hidden = !pending;
        rejectBtn.hidden = !pending;
      },
    };
  }

  // --- AgentReview -------------------------------------------------------------------
  // Панель ревью изменений агента после успешного завершения:
  // «Принять изменения» (merge в исходную ветку + pop stash) и
  // «Отменить изменения» (удаление агентской ветки + pop stash).
  function AgentReview(container) {
    const root = el("div", "agent-review");
    root.hidden = true;
    const title = el("div", "agent-review__title", "🔍 Изменения агента ожидают ревью");
    const info = el("div", "agent-review__info");
    const acceptBtn = el("button", "agent-btn agent-btn--approve", "✓ Принять изменения");
    const discardBtn = el("button", "agent-btn agent-btn--reject", "✗ Отменить изменения");
    const status = el("div", "agent-review__status");
    root.append(title, info, acceptBtn, discardBtn, status);
    container.appendChild(root);

    let sessionId = null;

    async function decide(action) {
      if (!sessionId) return;
      acceptBtn.disabled = true;
      discardBtn.disabled = true;
      status.textContent = action === "accept" ? "Слияние…" : "Отмена…";
      try {
        await apiJSON("/session/" + sessionId + "/" + action, { method: "POST", body: "{}" });
        root.hidden = true;
        status.textContent = "";
      } catch (e) {
        status.textContent = "Ошибка: " + e.message;
        acceptBtn.disabled = false;
        discardBtn.disabled = false;
      }
    }
    acceptBtn.addEventListener("click", () => decide("accept"));
    discardBtn.addEventListener("click", () => decide("discard"));

    return {
      show(id, ws) {
        sessionId = id;
        info.textContent = "Ветка " + ((ws && ws.branch) || "?") + " → " +
          ((ws && ws.original_branch) || "?") +
          (ws && ws.stash_saved ? " · ваши незакоммиченные изменения сохранены в stash" : "");
        status.textContent = "";
        acceptBtn.disabled = false;
        discardBtn.disabled = false;
        root.hidden = false;
      },
      hide() { root.hidden = true; sessionId = null; },
    };
  }

  // --- AgentHistory ------------------------------------------------------------------
  // Список прошлых сессий (GET /api/agent/sessions).
  function AgentHistory(container, opts) {
    const root = el("div", "agent-history");
    container.appendChild(root);

    async function refresh() {
      let list;
      try {
        list = await apiJSON("/sessions");
      } catch (e) {
        root.innerHTML = "";
        root.appendChild(el("div", "agent-history__empty", "История недоступна: " + e.message));
        return;
      }
      root.innerHTML = "";
      if (!list.length) {
        root.appendChild(el("div", "agent-history__empty", "Сессий пока нет"));
        return;
      }
      for (const s of list) {
        const row = el("div", "agent-history__row");
        const id = (s.id || "").slice(0, 8);
        row.appendChild(el("span", "agent-history__id", id));
        row.appendChild(el("span", "agent-history__status agent-history__status--" + s.status, s.status));
        row.appendChild(el("span", "agent-history__task", s.task));
        row.appendChild(el("span", "agent-history__meta",
          "итераций: " + (s.iterations || 0) + " · токены: " + (s.tokens_used || 0)));
        if (opts && opts.onSelect) {
          row.addEventListener("click", () => opts.onSelect(s));
        }
        root.appendChild(row);
      }
    }

    return { refresh };
  }

  // --- AgentApproval ------------------------------------------------------------------
  // Модальное окно подтверждения операции.
  function AgentApproval(handlers) {
    const overlay = el("div", "agent-approval-overlay");
    overlay.hidden = true;
    const box = el("div", "agent-approval");
    const title = el("div", "agent-approval__title", "⏸ Подтверждение операции");
    const body = el("div", "agent-approval__body");
    const approveBtn = el("button", "agent-btn agent-btn--approve", "✓ Approve (Enter)");
    const rejectBtn = el("button", "agent-btn agent-btn--reject", "✗ Reject (Esc)");
    approveBtn.addEventListener("click", () => handlers.onDecision && handlers.onDecision(true));
    rejectBtn.addEventListener("click", () => handlers.onDecision && handlers.onDecision(false));
    box.append(title, body, approveBtn, rejectBtn);
    overlay.appendChild(box);
    document.body.appendChild(overlay);

    let current = null;

    function onKey(e) {
      if (!current) return;
      if (e.key === "Enter") { e.preventDefault(); handlers.onDecision && handlers.onDecision(true); }
      if (e.key === "Escape") { e.preventDefault(); handlers.onDecision && handlers.onDecision(false); }
    }
    document.addEventListener("keydown", onKey);

    return {
      show(req) {
        current = req;
        body.innerHTML = "";
        body.appendChild(el("div", null, "Инструмент: " + (req.tool || "?")));
        if (req.risk) body.appendChild(el("div", null, "Риск: " + String(req.risk).toUpperCase()));
        if (req.reason) body.appendChild(el("div", null, "Причина: " + req.reason));
        if (req.args && Object.keys(req.args).length) {
          body.appendChild(el("pre", "agent-approval__args", JSON.stringify(req.args, null, 2)));
        }
        overlay.hidden = false;
      },
      hide() { current = null; overlay.hidden = true; },
    };
  }

  // --- Стрим и браузерные уведомления ----------------------------------------------

  function notifyBrowser(title, bodyText) {
    try {
      if (typeof Notification !== "undefined" && Notification.permission === "granted") {
        new Notification(title, { body: bodyText });
      }
    } catch (_) { /* Notification API недоступен */ }
  }

  function connectStream(sessionId, handlers) {
    const es = new EventSource(API + "/session/" + sessionId + "/stream");
    const types = ["thought", "tool_call", "tool_result", "approval_required",
      "completed", "error", "cancelled", "progress",
      "workspace_accepted", "workspace_discarded", "workspace_error"];
    for (const type of types) {
      es.addEventListener(type, (e) => {
        let data = {};
        try { data = JSON.parse(e.data); } catch (_) { /* пустой data */ }
        handlers.onEvent({ type: type, data: data });
      });
    }
    return es;
  }

  // --- Mount: сборка всего виджета ---------------------------------------------------

  function mount(opts) {
    if (typeof Notification !== "undefined" && Notification.permission === "default") {
      Notification.requestPermission();
    }

    const chat = AgentChat(opts.chatEl);
    const progress = AgentProgress(opts.progressEl);
    const review = AgentReview(opts.reviewEl || opts.chatEl);
    let controls, history, approval;
    let es = null;
    let sessionId = null;

    function approve(approved) {
      apiJSON("/session/" + sessionId + "/approve", {
        method: "POST",
        body: JSON.stringify({ approved: approved }),
      }).catch(() => {});
      approval.hide();
      controls.setApproval(false);
    }

    approval = AgentApproval({ onDecision: approve });
    controls = AgentControls(opts.controlsEl, {
      onStart: async () => {
        const task = (opts.taskInput && opts.taskInput.value) || "";
        if (!task.trim()) return;
        chat.clear();
        review.hide();
        let res;
        try {
          res = await apiJSON("/run", { method: "POST", body: JSON.stringify({ task: task }) });
        } catch (e) {
          chat.handleEvent({ type: "error", data: { message: e.message } });
          return;
        }
        sessionId = res.session_id;
        controls.setRunning(true);
        if (es) es.close();
        es = connectStream(sessionId, {
          onEvent(ev) {
            chat.handleEvent(ev);
            if (ev.type === "progress") progress.update(ev.data);
            if (ev.type === "approval_required") { approval.show(ev.data); controls.setApproval(true); }
            if (ev.type === "completed") {
              if (ev.data.requires_review) review.show(sessionId, ev.data.workspace);
            }
            if (ev.type === "workspace_accepted" || ev.type === "workspace_discarded") {
              review.hide();
              history.refresh();
            }
            if (ev.type === "completed" || ev.type === "error" || ev.type === "cancelled") {
              controls.setRunning(false);
              controls.setApproval(false);
              approval.hide();
              history.refresh();
              notifyBrowser("Агент: " + ev.type,
                ev.data.summary || ev.data.message || sessionId);
            }
          },
        });
      },
      onStop: () => {
        if (sessionId) {
          apiJSON("/session/" + sessionId + "/cancel", { method: "POST", body: "{}" }).catch(() => {});
        }
      },
      onApprove: approve,
    });
    history = AgentHistory(opts.historyEl, {
      onSelect(s) {
        // Открытие завершённой сессии: реплей её событий в чате.
        apiJSON("/session/" + s.id).then((snap) => {
          chat.clear();
          sessionId = s.id;
          for (const ev of snap.events || []) chat.handleEvent(ev);
          // Ревью восстанавливается после перезагрузки страницы.
          if (snap.requires_review) review.show(s.id, snap.workspace);
          else review.hide();
        });
      },
    });

    history.refresh();
    return { chat, progress, controls, history, approval, review };
  }

  window.AgentUI = {
    AgentChat,
    AgentControls,
    AgentProgress,
    AgentHistory,
    AgentApproval,
    AgentReview,
    AgentToolOutput,
    connectStream,
    mount,
  };
})();

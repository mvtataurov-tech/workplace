'use strict';

// ---- Представление таск-трекера ---------------------------------------------
// Веб-версия TUI task_tracker (internal/ui/task_tracker.go): дерево
// Epic → Feature → Story, синхронизация статусов с PR, создание историй
// с feature-веткой. Компоненты: TaskTree (корень), EpicNode/FeatureNode/
// StoryNode (узлы), TaskDetails (модалка), SyncButton. Real-time —
// WebSocket /ws/tasks (snapshot + батчи событий); локальные изменения
// применяются оптимистично и сверяются с ответом сервера.

(() => {
  const $ = (id) => document.getElementById(id);

  const els = {
    viewSeg: $('view-seg'),
    chatView: document.querySelector('main.chat'),
    tasksView: $('view-tasks'),
    agentView: $('view-agent'),
    title: $('tt-title'), tree: $('tt-tree'), notice: $('tt-notice'),
    search: $('tt-search'), filter: $('tt-filter'), addFeature: $('tt-add-feature'),
    sync: $('tt-sync'), syncInfo: $('tt-sync-info'), conn: $('tt-conn'),
    menu: $('tt-menu'),
    details: $('tt-details'), dTitle: $('tt-d-title'), dMeta: $('tt-d-meta'),
    dContent: $('tt-d-content'), dStatuses: $('tt-d-statuses'),
    dBranchRow: $('tt-d-branch-row'), dBranch: $('tt-d-branch'), dPR: $('tt-d-pr'),
    dRepo: $('tt-d-repo'), dClose: $('tt-details-close'), dCreatePR: $('tt-d-createpr'),
    create: $('tt-create'), cForm: $('tt-create-form'), cTitle: $('tt-c-title'),
    cParent: $('tt-c-parent'), cMsg: $('tt-c-msg'), cCancel: $('tt-create-cancel'),
  };

  const STATUS_LABEL = { draft: 'черновик', in_progress: 'в работе', done: 'выполнено' };
  // Зеркало серверной валидации переходов (только вперёд + no-op).
  const NEXT_STATUS = { draft: ['in_progress'], in_progress: ['done'], done: [] };

  const tt = {
    tree: null, filter: 'all', search: '',
    collapsed: loadJSON('workplace-tt-collapsed', {}),
    repoBase: loadStr('workplace-tt-repo'),
    ws: null, wsAttempt: 0, inited: false, syncing: false, current: null,
  };

  function loadJSON(key, dflt) {
    try { const v = JSON.parse(localStorage.getItem(key)); return v == null ? dflt : v; }
    catch (_) { return dflt; }
  }
  function saveJSON(key, val) { try { localStorage.setItem(key, JSON.stringify(val)); } catch (_) {} }
  function loadStr(key) {
    try { return localStorage.getItem(key) || ''; } catch (_) { return ''; }
  }
  function saveStr(key, val) { try { localStorage.setItem(key, val); } catch (_) {} }

  async function api(method, url, body) {
    const resp = await fetch(url, {
      method,
      headers: body === undefined ? {} : { 'Content-Type': 'application/json' },
      body: body === undefined ? undefined : JSON.stringify(body),
    });
    let data = null;
    try { data = await resp.json(); } catch (_) { /* пустой ответ */ }
    if (!resp.ok) throw new Error((data && data.error) || resp.statusText);
    return data;
  }

  function notice(text, ok) {
    els.notice.textContent = text || '';
    els.notice.classList.toggle('ok', !!ok);
    els.notice.hidden = !text;
  }

  // ---- Данные ----------------------------------------------------------------

  async function loadTree() { tt.tree = await api('GET', '/api/tasks/tree'); render(); }
  async function refreshTree() {
    try { await loadTree(); }
    catch (err) { notice('Дерево не загружено: ' + err.message); }
  }

  // findNode — поиск истории/фичи по ID: {kind, node, parent}.
  function findNode(id) {
    if (!tt.tree || !id) return null;
    for (const fn of (tt.tree.Features || [])) {
      if (fn.ID === id) return { kind: 'feature', node: fn, parent: null };
      for (const st of (fn.Stories || [])) {
        if (st.ID === id) return { kind: 'story', node: st, parent: fn };
      }
    }
    return null;
  }

  // effectiveStatus — зеркало domain.FeatureNode.EffectiveStatus:
  // все done → done; есть работа → in_progress; иначе draft.
  function effectiveStatus(node) {
    const stories = node.Stories || [];
    if (!stories.length) return node.Status || 'draft';
    let done = 0, active = 0;
    for (const st of stories) {
      if (st.Status === 'done') done++;
      else if (st.Status === 'in_progress') active++;
    }
    if (done === stories.length) return 'done';
    if (done + active > 0) return 'in_progress';
    return 'draft';
  }

  // ---- Рендер ------------------------------------------------------------------

  function el(tag, cls, text) {
    const e = document.createElement(tag);
    if (cls) e.className = cls;
    if (text != null) e.textContent = text;
    return e;
  }

  function badge(status) {
    return el('span', 'tt-badge st-' + (status || 'draft'), STATUS_LABEL[status] || status);
  }

  function isCollapsed(id) { return !!tt.collapsed[id]; }
  function toggleCollapse(id) {
    if (tt.collapsed[id]) delete tt.collapsed[id];
    else tt.collapsed[id] = true;
    saveJSON('workplace-tt-collapsed', tt.collapsed);
    render();
  }

  // Поиск и фильтр по статусу.
  function matchText(s) { return !tt.search || String(s).toLowerCase().includes(tt.search); }
  function storyVisible(st) {
    if (tt.filter !== 'all' && st.Status !== tt.filter) return false;
    return matchText(st.Title) || matchText(st.ID);
  }
  function featureVisible(fn) {
    const own = (tt.filter === 'all' || effectiveStatus(fn) === tt.filter) &&
      (matchText(fn.Title) || matchText(fn.ID));
    return own || (fn.Stories || []).some((st) => storyVisible(st));
  }

  // TaskTree — корневой компонент.
  function render() {
    const root = els.tree;
    root.textContent = '';
    if (!tt.tree) { root.append(el('p', 'hint', 'Дерево не загружено.')); return; }
    els.title.textContent = tt.tree.EpicTitle || 'Дерево задач';

    const features = (tt.tree.Features || []).filter(featureVisible);
    if (!features.length) {
      root.append(el('p', 'hint', 'Задач нет' + (tt.search ? ` по запросу «${tt.search}»` : '')));
      return;
    }
    for (const fn of features) root.append(renderFeature(fn));
  }

  // FeatureNode — узел фичи с потомками-историями.
  function renderFeature(fn) {
    const wrap = el('div', 'tt-node');
    const row = nodeRow({ kind: 'feature', id: fn.ID, title: fn.Title, status: effectiveStatus(fn), count: (fn.Stories || []).length });
    row.addEventListener('click', () => toggleCollapse(fn.ID));
    attachMenu(row, { kind: 'feature', node: fn });
    wrap.append(row);

    const kids = el('div', 'tt-kids');
    if (!isCollapsed(fn.ID)) {
      for (const st of (fn.Stories || []).filter(storyVisible)) kids.append(renderStory(st, fn));
    }
    wrap.append(kids);
    return wrap;
  }

  // StoryNode — лист дерева: статус, ветка, ссылка на PR.
  function renderStory(st, fn) {
    const row = nodeRow({ kind: 'story', id: st.ID, title: st.Title, status: st.Status || 'draft' });
    if (st.Branch) {
      row.append(el('code', 'tt-branch', st.Branch));
      if (st.PRNumber > 0 && tt.repoBase) {
        const a = el('a', 'tt-pr', 'PR #' + st.PRNumber);
        a.href = prURL(st.PRNumber);
        a.target = '_blank';
        a.rel = 'noopener';
        a.addEventListener('click', (e) => e.stopPropagation());
        row.append(a);
      }
    }
    row.title = 'Клик — детали; правый клик — меню';
    row.addEventListener('click', () => openDetails({ kind: 'story', node: st, parent: fn }));
    attachMenu(row, { kind: 'story', node: st });
    return row;
  }

  function nodeRow(o) {
    const row = el('div', 'tt-row tt-' + o.kind);
    row.dataset.id = o.id;
    row.append(el('span', 'tt-toggle', o.kind === 'story' ? '' : (isCollapsed(o.id) ? '▸' : '▾')));
    row.append(badge(o.status));
    row.append(el('span', 'tt-name', o.title));
    row.append(el('span', 'tt-idchip', o.id));
    if (o.count != null) row.append(el('span', 'tt-count', String(o.count)));
    return row;
  }

  // ---- Контекстное меню ----------------------------------------------------------

  function attachMenu(row, ref) {
    row.addEventListener('contextmenu', (e) => { e.preventDefault(); openMenu(e.clientX, e.clientY, ref); });
  }

  function openMenu(x, y, ref) {
    const m = els.menu;
    m.textContent = '';
    const items = [];
    if (ref.kind === 'story') {
      items.push(['Детали…', () => openDetails(ref)]);
    } else {
      items.push(['＋ Создать историю…', () => openCreate('story', ref.node.ID)]);
      items.push(['Детали…', () => openDetails(ref)]);
    }
    items.push(['⟳ Синхронизировать с PR', sync]);
    for (const [label, fn] of items) {
      const li = el('li', null, label);
      li.addEventListener('click', () => { closeMenu(); fn(); });
      m.append(li);
    }
    m.hidden = false;
    m.style.left = Math.min(x, window.innerWidth - 230) + 'px';
    m.style.top = Math.min(y, window.innerHeight - items.length * 36 - 12) + 'px';
  }
  function closeMenu() { els.menu.hidden = true; }
  document.addEventListener('click', (e) => { if (!els.menu.contains(e.target)) closeMenu(); });
  document.addEventListener('keydown', (e) => { if (e.key === 'Escape') closeMenu(); });

  // ---- Создание истории / фичи ------------------------------------------------------

  let createCtx = { kind: 'story', parentId: '' };
  function openCreate(kind, parentId) {
    createCtx = { kind, parentId };
    els.cForm.reset();
    els.cMsg.hidden = true;
    els.cTitle.textContent = kind === 'feature' ? 'Создать фичу' : 'Создать историю';
    els.cParent.textContent = kind === 'story'
      ? `Родитель: ${parentId || '(эпик)'} — будет создана ветка feature/<id>`
      : 'Фича создаётся под корнем эпика';
    els.create.showModal();
  }
  els.cForm.addEventListener('submit', async (e) => {
    e.preventDefault();
    const f = els.cForm.elements;
    const body = {
      id: f.id.value.trim(), parent_id: createCtx.parentId,
      title: f.title.value.trim(), priority: f.priority.value,
    };
    try {
      await api('POST', createCtx.kind === 'story' ? '/api/tasks/story' : '/api/tasks/feature', body);
      els.create.close();
      notice('Задача создана', true);
      await refreshTree(); // WS-событие task_created тоже придёт — вставка дедуплицируется по ID
    } catch (err) {
      els.cMsg.textContent = err.message;
      els.cMsg.hidden = false;
    }
  });
  els.cCancel.addEventListener('click', () => els.create.close());
  els.addFeature.addEventListener('click', () => openCreate('feature', tt.tree ? tt.tree.EpicID : ''));

  // ---- TaskDetails -------------------------------------------------------------------

  function prURL(n) { return tt.repoBase.replace(/\/+$/, '') + '/pull/' + n; }
  function createPRURL(branch) {
    if (!tt.repoBase) return '';
    return tt.repoBase.replace(/\/+$/, '') + '/compare/main...' + branch + '?expand=1';
  }

  function openDetails(ref) {
    tt.current = ref;
    const n = ref.node;
    const eff = ref.kind === 'feature' ? effectiveStatus(n) : (n.Status || 'draft');
    els.dTitle.textContent = n.Title;
    els.dMeta.textContent = `${ref.kind === 'feature' ? 'Фича' : 'История'} · ${n.ID}` +
      (n.Priority ? ` · приоритет: ${n.Priority}` : '');

    els.dContent.textContent = '';
    if (n.Content) {
      if (window.renderMarkdown) renderMarkdown(n.Content, els.dContent);
      else els.dContent.textContent = n.Content;
    } else {
      els.dContent.append(el('p', 'hint', 'Описание пустo.'));
    }

    // Кнопки статусов с валидацией переходов (зеркало сервера).
    els.dStatuses.textContent = '';
    for (const s of ['draft', 'in_progress', 'done']) {
      const b = el('button', 'tt-status-btn' + (s === eff ? ' cur' : ''), STATUS_LABEL[s]);
      b.type = 'button';
      const allowed = s === eff || (NEXT_STATUS[eff] || []).includes(s);
      b.disabled = !allowed;
      if (!allowed) b.title = 'Недопустимый переход из «' + (STATUS_LABEL[eff] || eff) + '»';
      b.addEventListener('click', () => changeStatus(ref, s));
      els.dStatuses.append(b);
    }

    const branch = ref.kind === 'story' ? (n.Branch || '') : '';
    els.dBranchRow.hidden = !branch;
    if (branch) {
      els.dBranch.textContent = branch;
      const url = n.PRNumber > 0 && tt.repoBase ? prURL(n.PRNumber) : createPRURL(branch);
      els.dPR.hidden = !url;
      if (url) { els.dPR.href = url; els.dPR.textContent = `PR #${n.PRNumber} ↗`; }
    }
    els.dRepo.value = tt.repoBase;
    els.details.showModal();
  }

  els.dClose.addEventListener('click', () => els.details.close());
  els.dRepo.addEventListener('change', () => {
    tt.repoBase = els.dRepo.value.trim();
    saveStr('workplace-tt-repo', tt.repoBase);
    render();
  });
  els.dCreatePR.addEventListener('click', () => {
    const ref = tt.current;
    if (!ref) return;
    const branch = (ref.kind === 'story' ? (ref.node.Branch || '') : '') || ('feature/' + ref.node.ID);
    if (!tt.repoBase) { notice('Укажите базовый URL репозитория в окне задачи.'); return; }
    window.open(createPRURL(branch), '_blank', 'noopener');
  });

  // Оптимистичное обновление статуса: UI сразу, потом подтверждение сервера.
  async function changeStatus(ref, next) {
    const cur = ref.node.Status;
    if (next === cur) return;
    ref.node.Status = next;
    render();
    try {
      await api('PATCH', '/api/tasks/' + encodeURIComponent(ref.node.ID) + '/status', { status: next });
    } catch (err) {
      ref.node.Status = cur; // откат оптимистичного обновления
      render();
      notice('Статус не изменён: ' + err.message);
    }
  }

  // ---- SyncButton ----------------------------------------------------------------------

  async function sync() {
    if (tt.syncing || !tt.tree) return;
    tt.syncing = true;
    els.sync.disabled = true;
    els.sync.textContent = '⟳ Синхронизация…';
    try {
      const r = await api('POST', '/api/tasks/sync', {});
      const changed = (r.changed || []).length;
      els.syncInfo.textContent = `Синхронизировано: ${changed} · ${new Date().toLocaleTimeString()}`;
      if (r.warnings) notice(r.warnings.join('; '));
      await refreshTree();
    } catch (err) {
      notice('Синхронизация: ' + err.message);
    } finally {
      tt.syncing = false;
      els.sync.disabled = false;
      els.sync.textContent = '⟳ Синхронизировать';
    }
  }
  els.sync.addEventListener('click', sync);

  // ---- WebSocket-клиент ------------------------------------------------------------------

  function setConn(on) {
    els.conn.textContent = on ? '● ws' : '○ ws';
    els.conn.title = on ? 'WebSocket: подключено' : 'WebSocket: нет соединения (повтор…)';
    els.conn.classList.toggle('on', !!on);
  }

  function connectWS() {
    let ws;
    try {
      ws = new WebSocket((location.protocol === 'https:' ? 'wss://' : 'ws://') + location.host + '/ws/tasks');
    } catch (_) { scheduleReconnect(); return; }
    tt.ws = ws;
    ws.onopen = () => { tt.wsAttempt = 0; setConn(true); };
    ws.onmessage = (e) => {
      let msg;
      try { msg = JSON.parse(e.data); } catch (_) { return; }
      if (msg.type === 'snapshot') { tt.tree = msg.data; render(); }
      else if (msg.type === 'batch') { for (const ev of (msg.events || [])) applyEvent(ev); }
    };
    ws.onclose = () => { setConn(false); scheduleReconnect(); };
  }
  function scheduleReconnect() {
    const delay = Math.min(30000, 1000 * Math.pow(2, tt.wsAttempt++));
    setTimeout(connectWS, delay);
  }

  // Инкрементальные обновления: не перерисовываем всё дерево из REST.
  function applyEvent(ev) {
    if (!tt.tree || !ev) return;
    const d = ev.data || {};
    if (ev.type === 'task_created') { insertFromEvent(d); render(); }
    else if (ev.type === 'task_updated') {
      const ref = findNode(d.id);
      if (ref) { ref.node.Status = d.status; render(); }
    } else if (ev.type === 'tree_synced') { refreshTree(); }
  }

  function insertFromEvent(d) {
    if (!d.id || findNode(d.id)) return; // дедупликация с ответом REST
    let parent = null;
    if (d.kind === 'feature') {
      parent = { Stories: [] }; // фича без истории — кладём под корень эпика
      const node = { ID: d.id, ParentID: d.parent_id || '', Title: d.title || d.id, Status: d.status || 'draft', Stories: [] };
      (tt.tree.Features = tt.tree.Features || []).push(node);
      return;
    }
    const p = findNode(d.parent_id);
    parent = p && p.kind === 'feature' ? p.node : null;
    if (!parent) return;
    const node = {
      ID: d.id, ParentID: d.parent_id || '', Title: d.title || d.id,
      Status: d.status || 'draft', Branch: d.branch || '',
    };
    (parent.Stories = parent.Stories || []).push(node);
  }

  // ---- Тулбар и переключение разделов ----------------------------------------------------

  els.search.addEventListener('input', () => { tt.search = els.search.value.trim().toLowerCase(); render(); });
  els.filter.addEventListener('change', () => { tt.filter = els.filter.value; render(); });

  els.viewSeg.addEventListener('click', (e) => {
    const b = e.target.closest('button[data-view]');
    if (!b) return;
    showView(b.dataset.view);
  });

  let agentInited = false;

  // Ленивый mount виджета агента (компоненты — /agent.js, AgentUI).
  function mountAgent() {
    $('agent-form').addEventListener('submit', (e) => e.preventDefault());
    if (!window.AgentUI) return;
    window.AgentUI.mount({
      chatEl: $('agent-chat'),
      controlsEl: $('agent-controls'),
      progressEl: $('agent-progress'),
      historyEl: $('agent-history'),
      reviewEl: $('agent-review'),
      taskInput: $('agent-task'),
    });
  }

  function showView(v) {
    for (const btn of els.viewSeg.querySelectorAll('button')) {
      btn.setAttribute('aria-pressed', String(btn.dataset.view === v));
    }
    els.chatView.hidden = v !== 'chat';
    els.tasksView.hidden = v !== 'tasks';
    els.agentView.hidden = v !== 'agent';
    if (v === 'tasks' && !tt.inited) {
      tt.inited = true;
      refreshTree();
      connectWS();
    }
    if (v === 'agent' && !agentInited) {
      agentInited = true;
      mountAgent();
    }
  }

  // ---- Переключение воркспейса ---------------------------------------------------------
  // Дерево задач принадлежит проекту: после успешного переключения
  // (событие из projects.js) перечитываем его из нового хранилища.
  window.addEventListener('workplace:workspace-switched', () => {
    tt.tree = null;
    render();
    if (tt.inited) refreshTree();
  });
})();

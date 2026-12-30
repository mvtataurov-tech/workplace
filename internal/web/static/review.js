'use strict';

// ---- Панель Review: staged-код сгенерированного кода (Monaco Editor) -------
//
// Поток:
//   1. POST /api/code/generate или команда чата «/generate <story_id>»
//      → app.CodeGenerator.GenerateAndStage: файлы попадают в staging-зону
//      (.workplace/staging/) без коммита.
//   2. SSE-событие code_ready (GET /api/events) → панель открывается и
//      подхватывает файлы (GET /api/code/staging).
//   3. Пользователь правит код в Monaco → PUT /api/code/staging/<path>.
//   4. «Применить и закоммитить» → POST /api/code/commit (CommitPending):
//      файлы применяются к проекту и фиксируются git-коммитом.
//
// Monaco грузится с CDN (CSP сервера разрешает cdn.jsdelivr.net); если
// загрузить не удалось (offline) — правка через обычную textarea.
//
// Весь модуль — в IIFE: top-level идентификаторы не должны конфликтовать
// с другими классическими скриптами (как в agent.js).

(function () {
  'use strict';

  const MONACO_BASE = 'https://cdn.jsdelivr.net/npm/monaco-editor@0.52.2/min';

  const review = {
    pending: false,
    storyId: '',
    files: [],          // [{path, content}] — снимок сервера
    contents: {},       // path → текущее содержимое (с правками пользователя)
    dirty: new Set(),   // пути с несохранёнными правками
    active: '',
    editor: null,       // Monaco editor (или null — fallback textarea)
    models: {},         // path → Monaco model
    monaco: null,
    loading: null,      // промис загрузки Monaco
  };

  const rv = {
    panel: $('review-panel'), btn: $('review-btn'), badge: $('review-badge'),
    story: $('review-story'), files: $('review-files'), editor: $('review-editor'),
    status: $('review-status'), commit: $('review-commit'), discard: $('review-discard'),
    close: $('review-close'),
  };

  // Языки Monaco по расширению файла (подсветка синтаксиса).
  const LANG_BY_EXT = {
    go: 'go', py: 'python', js: 'javascript', mjs: 'javascript', cjs: 'javascript',
    ts: 'typescript', tsx: 'typescript', jsx: 'javascript', json: 'json',
    md: 'markdown', html: 'html', htm: 'html', css: 'css', scss: 'scss',
    yaml: 'yaml', yml: 'yaml', sh: 'shell', bash: 'shell', sql: 'sql',
    rs: 'rust', java: 'java', rb: 'ruby', php: 'php', c: 'c', h: 'c', hpp: 'cpp',
    cpp: 'cpp', cc: 'cpp', cs: 'csharp', kt: 'kotlin', swift: 'swift', txt: 'plaintext',
  };

  function langFor(path) {
    const m = /\.([A-Za-z0-9]+)$/.exec(path || '');
    return (m && LANG_BY_EXT[m[1].toLowerCase()]) || 'plaintext';
  }

  // Путь для PUT: каждый сегмент экранируется (в пути бывают «/» поддиректорий).
  function stagingUrl(path) {
    return '/api/code/staging/' + path.split('/').map(encodeURIComponent).join('/');
  }

  function reviewStatus(text) { rv.status.textContent = text || ''; }

  function updateBadge(n) {
    rv.badge.hidden = !(n > 0);
    rv.badge.textContent = String(n);
  }

  // ---- Загрузка Monaco (CDN + blob-прокси для воркера) -----------------------

  self.MonacoEnvironment = {
    getWorkerUrl() {
      const blob = [
        `self.MonacoEnvironment={baseUrl:'${MONACO_BASE}/'};`,
        `importScripts('${MONACO_BASE}/vs/base/worker/workerMain.js');`,
      ].join('\n');
      return URL.createObjectURL(new Blob([blob], { type: 'text/javascript' }));
    },
  };

  function loadMonaco() {
    if (review.monaco) return Promise.resolve(review.monaco);
    if (review.loading) return review.loading;
    review.loading = new Promise((resolve, reject) => {
      if (!window.require) { reject(new Error('загрузчик Monaco не подключён')); return; }
      window.require.config({ paths: { vs: MONACO_BASE + '/vs' } });
      window.require(['vs/editor/editor.main'],
        () => { review.monaco = window.monaco; resolve(review.monaco); },
        (err) => reject(err || new Error('не удалось загрузить Monaco')));
    });
    return review.loading;
  }

  function monacoTheme() {
    const t = document.documentElement.dataset.theme ||
      (window.matchMedia && matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light');
    return t === 'dark' ? 'vs-dark' : 'vs';
  }

  async function ensureEditor() {
    let monaco;
    try {
      monaco = await loadMonaco();
    } catch (err) {
      reviewStatus('Monaco: ' + err.message + ' — правка через текстовое поле.');
      return null;
    }
    if (!review.editor) {
      review.editor = monaco.editor.create(rv.editor, {
        automaticLayout: true, theme: monacoTheme(), fontSize: 13,
        minimap: { enabled: false }, scrollBeyondLastLine: false,
        renderWhitespace: 'selection', tabSize: 4,
      });
      review.editor.onDidChangeModelContent(() => {
        if (!review.active) return;
        review.contents[review.active] = review.editor.getValue();
        review.dirty.add(review.active);
        renderFiles();
      });
    }
    monaco.editor.setTheme(monacoTheme());
    return monaco;
  }

  // Fallback: textarea, если Monaco не загрузилась (offline / CDN недоступен).
  function openFallback(path) {
    rv.editor.textContent = '';
    let ta = rv.editor.querySelector('textarea');
    if (!ta) {
      ta = document.createElement('textarea');
      ta.className = 'review-fallback';
      ta.spellcheck = false;
      ta.addEventListener('input', () => {
        review.contents[review.active] = ta.value;
        review.dirty.add(review.active);
        renderFiles();
      });
      rv.editor.append(ta);
    }
    ta.value = review.contents[path] != null ? review.contents[path] : '';
  }

  async function openFile(path) {
    review.active = path;
    const file = review.files.find((f) => f.path === path);
    if (!file) return;
    if (review.contents[path] === undefined) review.contents[path] = file.content;
    const monaco = await ensureEditor();
    if (monaco) {
      if (!review.models[path]) {
        review.models[path] = monaco.editor.createModel(review.contents[path], langFor(path));
      }
      review.editor.setModel(review.models[path]);
    } else {
      openFallback(path);
    }
    renderFiles();
  }

  // ---- Список файлов -----------------------------------------------------------

  function renderFiles() {
    rv.files.textContent = '';
    if (!review.files.length) {
      const p = document.createElement('span');
      p.className = 'hint';
      p.textContent = 'Pending-файлов нет.';
      rv.files.append(p);
      return;
    }
    for (const f of review.files) {
      const b = document.createElement('button');
      b.type = 'button';
      b.textContent = f.path;
      if (f.path === review.active) b.classList.add('active');
      if (review.dirty.has(f.path)) {
        b.classList.add('dirty');
        b.title = 'Есть несохранённые правки';
      }
      b.addEventListener('click', () => { openFile(f.path); });
      rv.files.append(b);
    }
  }

  // ---- Состояние staging-зоны ---------------------------------------------------

  function resetReview() {
    if (review.editor) review.editor.setModel(null);
    for (const m of Object.values(review.models)) {
      try { m.dispose(); } catch (_) { /* уже удалён */ }
    }
    review.models = {};
    review.files = [];
    review.contents = {};
    review.dirty.clear();
    review.active = '';
    review.pending = false;
    review.storyId = '';
    renderFiles();
    updateBadge(0);
  }

  async function refreshStaging() {
    const st = await api('GET', '/api/code/staging');
    review.pending = !!st.pending;
    review.storyId = st.story_id || '';
    review.files = st.files || [];
    // Правки пользователя важнее серверного снимка.
    for (const f of review.files) {
      if (!review.dirty.has(f.path)) review.contents[f.path] = f.content;
    }
    updateBadge(review.files.length);
    rv.story.textContent = review.storyId ? 'история: ' + review.storyId : '';
    rv.commit.disabled = !review.pending;
    rv.discard.disabled = !review.pending;
    if (!review.files.some((f) => f.path === review.active)) {
      review.active = review.files.length ? review.files[0].path : '';
    }
    if (review.active) await openFile(review.active);
    else renderFiles();
  }

  // ---- Панель ---------------------------------------------------------------------

  function openPanel() {
    rv.panel.hidden = false;
    rv.btn.setAttribute('aria-pressed', 'true');
    if (review.editor) review.editor.layout();
  }

  function closePanel() {
    rv.panel.hidden = true;
    rv.btn.setAttribute('aria-pressed', 'false');
  }

  rv.btn.addEventListener('click', () => { if (rv.panel.hidden) openPanel(); else closePanel(); });
  rv.close.addEventListener('click', closePanel);

  rv.commit.addEventListener('click', async () => {
    if (!review.pending) return;
    // Активный файл сохраняем в contents напрямую (модель может быть в фокусе).
    if (review.editor && review.active) review.contents[review.active] = review.editor.getValue();
    rv.commit.disabled = true;
    reviewStatus('Коммичу…');
    try {
      // Все изменённые файлы — в staging-зону.
      for (const p of review.dirty) {
        await api('PUT', stagingUrl(p), { content: review.contents[p] });
      }
      const res = await api('POST', '/api/code/commit', {});
      resetReview();
      closePanel();
      reviewStatus('');
      if (window.addMessage) {
        addMessage('assistant', '✅ Применено и закоммичено (' + (res.committed || []).join(', ') + '): ' + (res.message || ''));
      }
    } catch (err) {
      reviewStatus('Ошибка: ' + err.message);
    } finally {
      rv.commit.disabled = false;
    }
  });

  rv.discard.addEventListener('click', async () => {
    if (!review.pending) return;
    if (!confirm('Отменить pending-генерацию? Файлы staging-зоны будут удалены без коммита.')) return;
    try {
      await api('POST', '/api/code/discard', {});
      resetReview();
      closePanel();
      reviewStatus('');
    } catch (err) { reviewStatus('Ошибка: ' + err.message); }
  });

  // ---- SSE: code_ready / code_committed / code_discarded ----------------------------

  (function subscribeReview() {
    let es;
    try { es = new EventSource('/api/events'); } catch (_) { return; }
    es.addEventListener('code_ready', (e) => {
      let d = {};
      try { d = JSON.parse(e.data); } catch (_) { /* пустые данные */ }
      resetReview();
      review.storyId = d.story_id || '';
      openPanel();
      refreshStaging().catch((err) => reviewStatus('Ошибка: ' + err.message));
      // Предложение проверить код — пузыри из потока команды /generate
      // (source === "chat") его уже показывают.
      if (d.source !== 'chat' && window.addMessage) {
        addMessage('assistant', 'Код сгенерирован. Откройте панель Review для проверки и редактирования перед коммитом.');
      }
    });
    es.addEventListener('code_committed', () => { resetReview(); closePanel(); });
    es.addEventListener('code_discarded', () => { resetReview(); closePanel(); });
  })();

  // ---- Старт: есть ли что ревьюить (например, после перезагрузки страницы) ---------

  refreshStaging().catch(() => { /* генератор не подключён (501) — молча */ });
})();
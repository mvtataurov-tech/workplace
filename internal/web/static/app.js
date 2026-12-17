'use strict';

// ---- Вспомогательное ------------------------------------------------------

const $ = (id) => document.getElementById(id);
const els = {
  model: $('model'), messages: $('messages'), empty: $('empty'),
  progress: $('progress'), status: $('status'), bar: $('bar'), barFill: $('bar-fill'), barText: $('bar-text'),
  notice: $('notice'), composer: $('composer'), input: $('input'),
  send: $('send-btn'), stop: $('stop-btn'), retry: $('retry-btn'), cont: $('continue-btn'),
  clear: $('clear-btn'), themeSeg: $('theme-seg'), settingsBtn: $('settings-btn'),
};

const MIN_SPEED_WINDOW_MS = 250; // раньше скорость не показываем
const SPINNER = ['⠋', '⠙', '⠹', '⠸', '⠼', '⠴', '⠦', '⠧', '⠇', '⠏'];

function formatSeconds(ms) {
  return ms < 10000 ? (ms / 1000).toFixed(1) + ' сек' : Math.round(ms / 1000) + ' сек';
}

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

function showNotice(text, ok) {
  els.notice.textContent = text || '';
  els.notice.classList.toggle('ok', !!ok);
  els.notice.hidden = !text;
}

// ---- Тема -----------------------------------------------------------------

const THEMES = ['system', 'light', 'dark'];

function applyTheme(t) {
  if (t === 'system') document.documentElement.removeAttribute('data-theme');
  else document.documentElement.dataset.theme = t;
  for (const b of els.themeSeg.querySelectorAll('button')) {
    b.setAttribute('aria-pressed', String(b.dataset.themeValue === t));
  }
}
function setTheme(t) {
  if (!THEMES.includes(t)) t = 'system';
  try { localStorage.setItem('workplace-theme', t); } catch (_) { /* приватный режим */ }
  applyTheme(t);
}
let savedTheme = null;
try { savedTheme = localStorage.getItem('workplace-theme'); } catch (_) { /* недоступно */ }
applyTheme(THEMES.includes(savedTheme) ? savedTheme : 'system');
els.themeSeg.addEventListener('click', (e) => {
  const b = e.target.closest('button[data-theme-value]');
  if (b) setTheme(b.dataset.themeValue);
});

// ---- Сообщения ------------------------------------------------------------

function addMessage(role, text, cls) {
  els.empty.hidden = true;
  const box = document.createElement('div');
  box.className = 'msg ' + role + (cls ? ' ' + cls : '');
  const who = document.createElement('span');
  who.className = 'who';
  who.textContent = role === 'user' ? 'Вы' : 'AI';
  const body = document.createElement('div');
  body.className = 'body';
  box.append(who, body);

  const bubble = { box, body, raw: '', md: role === 'assistant', think: null, frame: 0 };
  if (bubble.md) {
    body.classList.add('md'); // ответ модели отрисовывается как Markdown (без HTML)
    if (!(cls || '').includes('cmd')) {
      who.append(copyButton(() => bubble.raw)); // копирует исходный текст ответа целиком
    }
  }
  els.messages.append(box);
  setBubbleText(bubble, text);
  scrollDown();
  return bubble;
}

// setBubbleText задаёт текст пузыря; Markdown перерисовывается не чаще
// одного раза за кадр — при стриминге это дёшево.
function setBubbleText(bubble, text) {
  bubble.raw = text;
  if (!bubble.md) { bubble.body.textContent = text; return; }
  if (bubble.frame) return;
  bubble.frame = requestAnimationFrame(() => {
    bubble.frame = 0;
    renderMarkdown(bubble.raw, bubble.body);
    scrollDown();
  });
}

function appendBubbleText(bubble, text) { setBubbleText(bubble, bubble.raw + text); }

// Блок рассуждений модели: сворачиваемый, не входит в ответ и историю.
function thinkBlock(bubble) {
  if (!bubble.think) {
    const d = document.createElement('details');
    d.className = 'think';
    d.open = true; // пока модель только рассуждает — показываем ход мыслей
    const sum = document.createElement('summary');
    const pre = document.createElement('div');
    pre.className = 'think-body';
    d.append(sum, pre);
    sum.addEventListener('click', () => { bubble.thinkTouched = true; });
    bubble.box.insertBefore(d, bubble.body);
    bubble.think = { d, sum, pre, chars: 0 };
  }
  return bubble.think;
}

function addReasoning(bubble, text) {
  const t = thinkBlock(bubble);
  t.pre.textContent += text;
  t.chars += text.length;
  t.sum.textContent = `Рассуждения (${t.chars} симв.) — идут…`;
  t.pre.scrollTop = t.pre.scrollHeight;
}

// Начался ответ или поток закончился: сворачиваем рассуждения.
function closeReasoning(bubble) {
  const t = bubble.think;
  if (!t) return;
  t.sum.textContent = `Рассуждения (${t.chars} симв.)`;
  if (!bubble.thinkTouched) t.d.open = false;
}

function scrollDown() {
  const m = els.messages;
  if (m.scrollHeight - m.scrollTop - m.clientHeight < 120) m.scrollTop = m.scrollHeight;
}

// ---- Прогресс стриминга (те же правила, что в TUI) -------------------------

// state: waiting | generating | done | cancelled | failed
const stream = {
  active: false, state: 'idle', tokens: 0, exact: false, max: 0, reasoning: 0,
  started: 0, firstToken: 0, finished: 0, controller: null, bubble: null, timer: null,
  notice: '', // статус клиента LLM: повтор, лимит, обрезка контекста, кэш
};

function speed(now) {
  if (!stream.firstToken || stream.tokens === 0) return 0;
  const end = stream.active ? now : stream.finished;
  const d = end - stream.firstToken;
  return d < MIN_SPEED_WINDOW_MS ? 0 : stream.tokens / (d / 1000);
}

function statusText(now) {
  const elapsed = (stream.active ? now : stream.finished) - stream.started;
  const sp = speed(now);
  switch (stream.state) {
    case 'waiting':
      if (stream.reasoning > 0) {
        return SPINNER[Math.floor(elapsed / 100) % SPINNER.length] + ` Рассуждаю… (${stream.reasoning} симв., ${formatSeconds(elapsed)})`;
      }
      return SPINNER[Math.floor(elapsed / 100) % SPINNER.length] + ' Думаю… (' + formatSeconds(elapsed) + ')';
    case 'generating':
      return sp > 0
        ? `Генерирую… (${stream.tokens} токенов, ${Math.round(sp)} ток/сек)`
        : `Генерирую… (${stream.tokens} токенов)`;
    case 'done':
      return `Завершено (${stream.tokens} токенов за ${formatSeconds(elapsed)})`;
    case 'cancelled':
      return `Отменено (${stream.tokens} токенов за ${formatSeconds(elapsed)}) — можно повторить`;
    case 'failed':
      return `Стриминг прерван (${stream.tokens} токенов за ${formatSeconds(elapsed)}) — можно повторить`;
  }
  return '';
}

function renderProgress() {
  if (stream.state === 'idle') { els.progress.hidden = true; return; }
  const now = Date.now();
  els.progress.hidden = false;
  els.status.textContent = statusText(now) + (stream.notice ? ' · ' + stream.notice : '');
  els.status.className = 'status' + (stream.state === 'done' ? ' done'
    : stream.state === 'cancelled' || stream.state === 'failed' ? ' fail' : '');

  const showBar = stream.state === 'generating';
  els.bar.parentElement.hidden = !showBar;
  if (!showBar) return;

  const sp = speed(now);
  let text = '';
  if (stream.max > 0) {
    const frac = Math.min(1, stream.tokens / stream.max);
    els.bar.classList.remove('indeterminate');
    els.barFill.style.width = (frac * 100).toFixed(1) + '%';
    els.bar.setAttribute('aria-valuenow', String(Math.round(frac * 100)));
    text = `${stream.tokens}/${stream.max} токенов`;
    if (sp > 0) {
      const eta = Math.max(0, stream.max - stream.tokens) / sp * 1000;
      text += ` (${Math.round(sp)} ток/сек)` + (eta > 0 ? ` · ещё ~${formatSeconds(eta)}` : '');
    }
  } else {
    els.bar.classList.add('indeterminate');
    els.barFill.style.width = '';
    els.bar.removeAttribute('aria-valuenow');
    text = `${stream.tokens} токенов` + (sp > 0 ? ` (${Math.round(sp)} ток/сек)` : '');
  }
  els.barText.textContent = text;
}

function setBusy(busy) {
  stream.active = busy;
  els.send.hidden = busy;
  els.stop.hidden = !busy;
  els.clear.disabled = busy;
  els.settingsBtn.disabled = busy;
  if (busy) {
    els.retry.hidden = true;
    els.cont.hidden = true;
    if (!stream.timer) stream.timer = setInterval(renderProgress, 200); // секундомер и скорость между токенами
  } else if (stream.timer) {
    clearInterval(stream.timer);
    stream.timer = null;
  }
}

function finish(state) {
  stream.state = state;
  stream.finished = Date.now();
  setBusy(false);
  if (stream.bubble) stream.bubble.box.classList.remove('streaming');
  els.retry.hidden = !(state === 'cancelled' || state === 'failed');
  renderProgress();
  els.input.focus();
}

// ---- SSE поверх fetch (нужен POST, EventSource умеет только GET) ----------

async function* readEvents(resp) {
  const reader = resp.body.getReader();
  const decoder = new TextDecoder();
  let buf = '';
  for (;;) {
    const { value, done } = await reader.read();
    if (done) break;
    buf += decoder.decode(value, { stream: true });
    let i;
    while ((i = buf.indexOf('\n\n')) >= 0) {
      const raw = buf.slice(0, i);
      buf = buf.slice(i + 2);
      let event = 'message';
      const data = [];
      for (const line of raw.split('\n')) {
        if (line.startsWith('event:')) event = line.slice(6).trim();
        else if (line.startsWith('data:')) data.push(line.slice(5).trimStart());
      }
      if (data.length) yield { event, data: JSON.parse(data.join('\n')) };
    }
  }
}

const CMD_RE = /^\/(cache-stats|clear-cache)$/i;

async function startChat(payload, userText) {
  if (stream.active) return;
  showNotice('');

  // Серверные команды (/cache-stats, /clear-cache) не попадают в историю модели,
  // поэтому их пузыри помечаются cmd и не считаются «последним вопросом» для повтора.
  const isCmd = !payload.retry && CMD_RE.test(userText.trim());
  if (payload.retry) removeLastExchange();
  else addMessage('user', userText, isCmd ? 'cmd' : '');

  Object.assign(stream, {
    state: 'waiting', tokens: 0, reasoning: 0, exact: false, started: Date.now(), firstToken: 0, finished: 0, notice: '',
    controller: new AbortController(),
  });
  stream.max = Number(els.model.dataset.max || 0);
  stream.bubble = addMessage('assistant', '', isCmd ? 'streaming cmd' : 'streaming');
  setBusy(true);
  renderProgress();

  let outcome = 'done';
  let truncated = false; // finish_reason=length: ответ обрезан лимитом токенов
  try {
    const resp = await fetch('/api/chat', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
      signal: stream.controller.signal,
    });
    if (!resp.ok) {
      let msg = resp.statusText;
      try { msg = (await resp.json()).error || msg; } catch (_) { /* не JSON */ }
      throw new Error(msg);
    }
    for await (const { event, data } of readEvents(resp)) {
      if (event === 'start') {
        stream.max = data.maxTokens || 0;
      } else if (event === 'token') {
        if (!stream.firstToken) closeReasoning(stream.bubble);
        appendBubbleText(stream.bubble, data.t);
        if (!stream.firstToken) stream.firstToken = Date.now();
        stream.state = 'generating';
        if (!stream.exact) stream.tokens++; // один фрагмент ≈ один токен
        scrollDown();
        renderProgress();
      } else if (event === 'reasoning') {
        stream.reasoning += data.t.length;
        addReasoning(stream.bubble, data.t);
        renderProgress();
      } else if (event === 'status') {
        stream.notice = data.message || '';
        renderProgress();
      } else if (event === 'usage') {
        stream.tokens = data.completionTokens;
        stream.exact = true;
      } else if (event === 'done') {
        stream.tokens = data.tokens;
        outcome = 'done';
        truncated = data.finish === 'length';
      } else if (event === 'error') {
        stream.tokens = data.tokens;
        stream.bubble.box.classList.add('error');
        appendBubbleText(stream.bubble, (stream.bubble.raw ? '\n' : '') + (stream.bubble.raw ? '⚠ Стриминг прерван: ' : '⚠ Ошибка: ') + data.message);
        outcome = 'failed';
      }
    }
  } catch (err) {
    if (err.name === 'AbortError') {
      outcome = 'cancelled';
    } else {
      outcome = 'failed';
      stream.bubble.box.classList.add('error');
      appendBubbleText(stream.bubble, (stream.bubble.raw ? '\n' : '') + '⚠ Ошибка: ' + err.message);
    }
  }
  closeReasoning(stream.bubble);
  if (!stream.bubble.raw && !stream.bubble.think) stream.bubble.box.remove();
  finish(outcome);
  els.cont.hidden = !(outcome === 'done' && truncated);
  if (outcome === 'done' && truncated) showNotice('Ответ обрезан лимитом токенов. Нажмите «Продолжить» или увеличьте лимит в настройках.');
}

// Повтор: убираем из ленты частичный ответ после последнего вопроса
// (сервер так же обрезает историю); сам вопрос остаётся.
function removeLastExchange() {
  const msgs = els.messages.querySelectorAll('.msg');
  for (let i = msgs.length - 1; i >= 0; i--) {
    const m = msgs[i];
    if (m.classList.contains('user') && !m.classList.contains('cmd')) break;
    m.remove();
  }
}

function lastUserText() {
  const users = els.messages.querySelectorAll('.msg.user:not(.cmd) .body');
  return users.length ? users[users.length - 1].textContent : '';
}

function send() {
  const text = els.input.value.trim();
  if (!text || stream.active) return;
  els.input.value = '';
  autosize();
  startChat({ message: text, retry: false }, text);
}

function stop() {
  if (stream.active && stream.controller) stream.controller.abort(); // закрывает соединение → сервер отменяет запрос к LLM
}

els.composer.addEventListener('submit', (e) => { e.preventDefault(); send(); });
els.input.addEventListener('keydown', (e) => {
  if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) { e.preventDefault(); send(); }
});
document.addEventListener('keydown', (e) => { if (e.key === 'Escape' && stream.active) stop(); });
els.stop.addEventListener('click', stop);
els.cont.addEventListener('click', () => {
  if (stream.active) return;
  const text = 'Продолжи ответ с того места, где он оборвался.';
  startChat({ message: text, retry: false }, text);
});

// Поле ввода растёт вместе с текстом (до 200 px).
function autosize() {
  els.input.style.height = 'auto';
  els.input.style.height = Math.min(els.input.scrollHeight + 2, 200) + 'px';
}
els.input.addEventListener('input', autosize);

// Подсказки команд: подставляют и отправляют серверную команду.
document.querySelectorAll('[data-cmd]').forEach((b) => b.addEventListener('click', () => {
  if (stream.active) return;
  els.input.value = b.dataset.cmd;
  send();
}));
els.retry.addEventListener('click', () => { const t = lastUserText(); if (t) startChat({ retry: true }, t); });
els.clear.addEventListener('click', async () => {
  try {
    await api('POST', '/api/chat/clear', {});
    els.messages.querySelectorAll('.msg').forEach((m) => m.remove());
    els.empty.hidden = false;
    stream.state = 'idle';
    els.retry.hidden = true;
    els.cont.hidden = true;
    renderProgress();
    showNotice('');
  } catch (err) { showNotice(err.message); }
});
window.addEventListener('beforeunload', () => { if (stream.controller) stream.controller.abort(); });

// ---- Настройки ------------------------------------------------------------

const dlg = $('settings');
const form = $('settings-form');
const msg = $('settings-msg');
const LOCKABLE = ['endpoint', 'model', 'apiKey', 'maxTokens', 'streamUsage'];

function settingsMsg(text, ok) {
  msg.textContent = text || '';
  msg.classList.toggle('ok', !!ok);
  msg.hidden = !text;
}

// Список моделей сервера (GET /v1/models) для выпадающего списка поля «Модель».
async function loadModels(silent) {
  const btn = $('models-btn');
  btn.disabled = true;
  if (!silent) settingsMsg('Запрашиваю список моделей…', true);
  try {
    const r = await api('POST', '/api/models', collectSettings());
    if (!r.ok) throw new Error(r.error);
    const list = $('models-list');
    list.textContent = '';
    for (const id of r.models) {
      const o = document.createElement('option');
      o.value = id;
      list.append(o);
    }
    if (!silent) settingsMsg(r.models.length ? `Найдено моделей: ${r.models.length}. Выберите из списка в поле «Модель».` : 'Сервер не вернул ни одной модели', r.models.length > 0);
  } catch (err) {
    if (!silent) settingsMsg('Не удалось получить список моделей: ' + err.message);
  } finally {
    btn.disabled = form.elements.model.disabled;
  }
}
$('models-btn').addEventListener('click', () => loadModels(false));

function fillSettings(s) {
  const f = form.elements;
  f.endpoint.value = s.endpoint;
  f.model.value = s.model;
  f.apiKey.value = '';
  f.clearApiKey.checked = false;
  f.maxTokens.value = s.maxTokens || 0;
  f.timeoutSeconds.value = s.timeoutSeconds;
  f.temperature.value = s.temperature == null ? '' : s.temperature;
  f.systemPrompt.value = s.systemPrompt || '';
  f.streamUsage.checked = !!s.streamUsage;
  $('key-hint').textContent = s.apiKeySet ? 'Ключ задан. Оставьте поле пустым, чтобы не менять.' : 'Ключ не задан.';
  $('settings-path').textContent = 'Файл настроек: ' + s.configPath;

  const env = s.envOverrides || [];
  const proj = s.projectOverrides || [];
  const locked = env.concat(proj.filter((n) => !env.includes(n)));
  for (const name of LOCKABLE) form.elements[name].disabled = locked.includes(name);
  if (locked.includes('apiKey')) f.clearApiKey.disabled = true;
  const parts = [];
  if (env.length) parts.push('Заданы переменными окружения WORKPLACE_LLM_* и не редактируются здесь: ' + env.join(', ') + '.');
  if (proj.includes('model')) parts.push('Модель задана в .workplace/config.yaml (llm.model); чтобы изменить её, отредактируйте этот файл.');
  if (s.fallbackModel) parts.push('Запасная модель: ' + s.fallbackModel + ' (llm.fallback_model).');
  const note = $('env-note');
  note.hidden = parts.length === 0;
  note.textContent = parts.join(' ');
  $('models-btn').disabled = locked.includes('model');
}

function collectSettings() {
  const f = form.elements;
  const t = f.temperature.value.trim();
  return {
    endpoint: f.endpoint.value, model: f.model.value, apiKey: f.apiKey.value,
    clearApiKey: f.clearApiKey.checked,
    maxTokens: parseInt(f.maxTokens.value || '0', 10) || 0,
    timeoutSeconds: parseInt(f.timeoutSeconds.value || '0', 10) || 0,
    temperature: t === '' ? null : Number(t),
    systemPrompt: f.systemPrompt.value,
    streamUsage: f.streamUsage.checked,
  };
}

els.settingsBtn.addEventListener('click', async () => {
  settingsMsg('');
  try {
    fillSettings(await api('GET', '/api/settings'));
    dlg.showModal();
    if (!form.elements.model.disabled) loadModels(true);
  } catch (err) { showNotice(err.message); }
});
$('settings-cancel').addEventListener('click', () => dlg.close());

form.addEventListener('submit', async (e) => {
  e.preventDefault();
  settingsMsg('');
  try {
    const s = await api('PUT', '/api/settings', collectSettings());
    applyServerSettings(s);
    dlg.close();
    showNotice('Настройки сохранены', true);
    setTimeout(() => { if (els.notice.classList.contains('ok')) showNotice(''); }, 3000);
  } catch (err) { settingsMsg(err.message); }
});

$('test-btn').addEventListener('click', async () => {
  const btn = $('test-btn');
  btn.disabled = true;
  settingsMsg('Проверяю…', true);
  try {
    const r = await api('POST', '/api/settings/test', collectSettings());
    settingsMsg(r.ok ? `Соединение работает (${r.model || 'модель'}, ${r.ms} мс)` : 'Ошибка соединения: ' + r.error, r.ok);
  } catch (err) { settingsMsg(err.message); }
  btn.disabled = false;
});

function applyServerSettings(s) {
  els.model.textContent = s.model;
  els.model.dataset.max = String(s.maxTokens || 0);
}

// ---- Старт ----------------------------------------------------------------

(async function init() {
  try {
    const st = await api('GET', '/api/state');
    applyServerSettings({ model: st.model, maxTokens: st.maxTokens });
    for (const m of st.history) addMessage(m.role, m.content);
    if (st.busy) showNotice('Предыдущий ответ ещё генерируется на сервере.');
  } catch (err) { showNotice('Не удалось загрузить состояние: ' + err.message); }
  els.input.focus();
})();

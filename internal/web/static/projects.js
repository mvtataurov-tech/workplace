'use strict';

// ---- Управление проектами ---------------------------------------------------
// Кнопка «Проекты» в шапке открывает список проектов (GET /api/projects):
// выбор активного (POST /api/projects/{id}/select), создание и редактирование
// (POST /api/projects, PUT /api/projects/{id}), удаление (DELETE).
// Если папки репозитория нет, сервер отвечает needs_init — предлагаем
// создать её и выполнить git init (POST /api/projects/{id}/init).

(() => {
  const $ = (id) => document.getElementById(id);

  const els = {
    btn: $('projects-btn'), chip: $('project-chip'),
    dlg: $('projects'), list: $('projects-list'), msg: $('projects-msg'),
    add: $('projects-add'), close: $('projects-close'),
    formDlg: $('project-form-dlg'), form: $('project-form'),
    formTitle: $('project-form-title'), formMsg: $('project-form-msg'),
    formSave: $('project-form-save'), formCancel: $('project-form-cancel'),
    tasksView: $('view-tasks'),
  };

  const MODE_LABEL = { production: 'производство', stalker: 'сталкер' };

  const state = { projects: [], editing: null }; // editing — ID или null (создание)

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

  function msg(text, ok) {
    els.msg.textContent = text || '';
    els.msg.classList.toggle('ok', !!ok);
    els.msg.hidden = !text;
  }
  function formMsg(text, ok) {
    els.formMsg.textContent = text || '';
    els.formMsg.classList.toggle('ok', !!ok);
    els.formMsg.hidden = !text;
  }

  function el(tag, cls, text) {
    const e = document.createElement(tag);
    if (cls) e.className = cls;
    if (text != null) e.textContent = text;
    return e;
  }

  // ---- Список ---------------------------------------------------------------

  async function loadProjects() {
    state.projects = await api('GET', '/api/projects');
    render();
  }

  function activeProject() {
    return state.projects.find((p) => p.is_active) || null;
  }

  function renderChip() {
    const p = activeProject();
    const stalker = !!p && p.mode === 'stalker';
    els.chip.textContent = p ? p.name + (stalker ? ' · сталкер' : '') : '';
    els.chip.title = p
      ? 'Активный проект: ' + p.repository_path + ' (режим: ' + (MODE_LABEL[p.mode] || p.mode || 'производство') + ')'
      : 'Активный проект не выбран';
  }

  // applyMode — режим «Сталкер» скрывает производственные панели:
  // раздел «Задачи» (дерево Feature/Story) и всё, помеченное
  // data-production-only (панели этапов). Остаётся чат.
  function applyMode() {
    const p = activeProject();
    const stalker = !!p && p.mode === 'stalker';
    document.body.classList.toggle('mode-stalker', stalker);
    document.querySelectorAll('[data-production-only]').forEach((el) => { el.hidden = stalker; });
    if (stalker && !els.tasksView.hidden) {
      const chatBtn = document.querySelector('#view-seg button[data-view="chat"]');
      if (chatBtn) chatBtn.click(); // tasks.js переключит вид на чат
    }
  }

  function render() {
    renderChip();
    applyMode();
    els.list.textContent = '';
    if (!state.projects.length) {
      els.list.append(el('p', 'hint', 'Проектов пока нет. Создайте первый — укажите название и путь к репозиторию.'));
      return;
    }
    for (const p of state.projects) {
      const row = el('div', 'project-row' + (p.is_active ? ' active' : ''));

      const head = el('div', 'project-head');
      head.append(el('span', 'project-name', p.name));
      if (p.is_active) head.append(el('span', 'project-active-badge', 'активный'));
      const mode = p.mode || 'production';
      head.append(el('span', 'project-mode-badge' + (mode === 'stalker' ? ' stalker' : ''), MODE_LABEL[mode] || mode));
      head.append(el('span', 'tt-idchip', p.id));
      row.append(head);
      row.append(el('div', 'project-path', p.repository_path));
      if (p.description) row.append(el('p', 'project-desc', p.description));

      const actions = el('div', 'project-actions');
      if (!p.is_active) {
        actions.append(actionBtn('Выбрать', () => selectProject(p)));
      }
      actions.append(actionBtn('Изменить', () => openForm(p)));
      const del = actionBtn('Удалить', () => deleteProject(p));
      del.classList.add('danger');
      actions.append(del);
      row.append(actions);
      els.list.append(row);
    }
  }

  function actionBtn(label, onClick) {
    const b = el('button', null, label);
    b.type = 'button';
    b.addEventListener('click', onClick);
    return b;
  }

  // ---- Действия ---------------------------------------------------------------

  async function selectProject(p) {
    msg('');
    try {
      const r = await api('POST', `/api/projects/${encodeURIComponent(p.id)}/select`, {});
      if (r.needs_init) {
        const yes = confirm(`Папка «${p.repository_path}» не найдена.\nСоздать её и инициализировать git-репозиторий (git init)?`);
        if (!yes) { msg('Переключение отменено: папка репозитория не найдена.'); return; }
        await api('POST', `/api/projects/${encodeURIComponent(p.id)}/init`, {});
      }
      await loadProjects();
      msg(`Активный проект: ${p.name}`, true);
    } catch (err) { msg('Не удалось переключить проект: ' + err.message); }
  }

  async function deleteProject(p) {
    if (!confirm(`Удалить проект «${p.name}»?\nФайлы репозитория не затрагиваются.`)) return;
    msg('');
    try {
      await api('DELETE', `/api/projects/${encodeURIComponent(p.id)}`, {});
      await loadProjects();
      msg(`Проект «${p.name}» удалён`, true);
    } catch (err) { msg('Не удалось удалить проект: ' + err.message); }
  }

  // ---- Форма создания/редактирования ------------------------------------------

  function openForm(p) {
    state.editing = p ? p.id : null;
    els.formTitle.textContent = p ? 'Изменить проект' : 'Новый проект';
    els.formSave.textContent = p ? 'Сохранить' : 'Создать';
    const f = els.form.elements;
    f.name.value = p ? p.name : '';
    f.repository_path.value = p ? p.repository_path : '';
    f.description.value = p ? p.description : '';
    f.mode.value = p && p.mode === 'stalker' ? 'stalker' : 'production';
    formMsg('');
    els.formDlg.showModal();
    f.name.focus();
  }

  els.form.addEventListener('submit', async (e) => {
    e.preventDefault();
    formMsg('');
    const f = els.form.elements;
    const body = {
      name: f.name.value.trim(),
      repository_path: f.repository_path.value.trim(),
      description: f.description.value.trim(),
      mode: f.mode.value,
    };
    els.formSave.disabled = true;
    try {
      if (state.editing) {
        await api('PUT', `/api/projects/${encodeURIComponent(state.editing)}`, body);
      } else {
        await api('POST', '/api/projects', body);
      }
      els.formDlg.close();
      await loadProjects();
      msg(state.editing ? 'Проект обновлён' : 'Проект создан', true);
    } catch (err) {
      formMsg(err.message);
    } finally {
      els.formSave.disabled = false;
    }
  });

  els.formCancel.addEventListener('click', () => els.formDlg.close());
  els.add.addEventListener('click', () => openForm(null));
  els.close.addEventListener('click', () => els.dlg.close());

  els.btn.addEventListener('click', async () => {
    msg('');
    els.list.textContent = '';
    els.list.append(el('p', 'hint', 'Загрузка списка…'));
    els.dlg.showModal();
    try { await loadProjects(); }
    catch (err) { msg('Не удалось загрузить проекты: ' + err.message); }
  });

  // ---- Старт ------------------------------------------------------------------

  loadProjects().catch(() => { /* список обновится при открытии диалога */ });
})();

'use strict';

// Безопасный минимальный Markdown: DOM собирается через createElement и
// textContent, поэтому ответ модели не может внедрить HTML или скрипт.
// Поддерживается: ``` блоки кода, `код`, **жирный**, *курсив*, заголовки,
// списки, цитаты и ссылки http(s).

function mdEl(tag, className) {
  const e = document.createElement(tag);
  if (className) e.className = className;
  return e;
}

function copyText(text) {
  if (navigator.clipboard && window.isSecureContext) return navigator.clipboard.writeText(text);
  return new Promise((resolve, reject) => {
    const ta = document.createElement('textarea');
    ta.value = text;
    ta.setAttribute('readonly', '');
    ta.className = 'offscreen';
    document.body.append(ta);
    ta.select();
    try { document.execCommand('copy') ? resolve() : reject(new Error('copy')); } catch (e) { reject(e); } finally { ta.remove(); }
  });
}

// copyButton создаёт кнопку «Копировать»; getText вызывается в момент нажатия.
function copyButton(getText, label) {
  const b = mdEl('button', 'copy ghost');
  b.type = 'button';
  b.textContent = label || 'Копировать';
  b.addEventListener('click', async () => {
    try {
      await copyText(getText());
      b.textContent = 'Скопировано';
    } catch (_) {
      b.textContent = 'Не удалось';
    }
    setTimeout(() => { b.textContent = label || 'Копировать'; }, 1500);
  });
  return b;
}

function mdText(parent, text) {
  const parts = text.split('\n');
  parts.forEach((p, i) => {
    if (i > 0) parent.append(document.createElement('br'));
    if (p) parent.append(document.createTextNode(p));
  });
}

const MD_INLINE = /(`[^`\n]+`)|(\*\*[^*\n]+\*\*)|(\*[^*\s][^*\n]*\*)|(\[[^\]\n]+\]\(https?:\/\/[^\s)]+\))/g;

function mdInline(parent, text) {
  let last = 0;
  for (const m of text.matchAll(MD_INLINE)) {
    mdText(parent, text.slice(last, m.index));
    const tok = m[0];
    if (m[1]) {
      const c = mdEl('code'); c.textContent = tok.slice(1, -1); parent.append(c);
    } else if (m[2]) {
      const s = mdEl('strong'); mdInline(s, tok.slice(2, -2)); parent.append(s);
    } else if (m[3]) {
      const s = mdEl('em'); mdInline(s, tok.slice(1, -1)); parent.append(s);
    } else {
      const k = tok.indexOf('](');
      const a = mdEl('a');
      a.textContent = tok.slice(1, k);
      a.href = tok.slice(k + 2, -1);
      a.target = '_blank';
      a.rel = 'noopener noreferrer';
      parent.append(a);
    }
    last = m.index + tok.length;
  }
  mdText(parent, text.slice(last));
}

function mdCodeBlock(code, lang) {
  const box = mdEl('div', 'code');
  const head = mdEl('div', 'code-head');
  const l = mdEl('span', 'code-lang');
  l.textContent = lang || 'код';
  head.append(l, copyButton(() => code));
  const pre = mdEl('pre');
  const c = mdEl('code');
  c.textContent = code;
  pre.append(c);
  box.append(head, pre);
  return box;
}

const MD_BULLET = /^\s*[-*+]\s+(.*)$/;
const MD_NUMBER = /^\s*\d+[.)]\s+(.*)$/;

// renderMarkdown заменяет содержимое root отрисованным Markdown.
function renderMarkdown(src, root) {
  root.textContent = '';
  const lines = src.replace(/\r\n/g, '\n').split('\n');
  let para = [];
  const flush = () => {
    if (!para.length) return;
    const p = mdEl('p');
    mdInline(p, para.join('\n'));
    root.append(p);
    para = [];
  };
  let i = 0;
  while (i < lines.length) {
    const line = lines[i];
    const fence = /^\s*```\s*([\w+#.-]*)\s*$/.exec(line);
    if (fence) {
      flush();
      const code = [];
      i++;
      while (i < lines.length && !/^\s*```\s*$/.test(lines[i])) code.push(lines[i++]);
      i++; // закрывающая ограда (при стриминге её может ещё не быть)
      root.append(mdCodeBlock(code.join('\n'), fence[1]));
      continue;
    }
    const h = /^(#{1,6})\s+(.*)$/.exec(line);
    if (h) {
      flush();
      const e = mdEl('h' + Math.min(h[1].length + 2, 6));
      mdInline(e, h[2]);
      root.append(e);
      i++;
      continue;
    }
    const kind = MD_BULLET.test(line) ? MD_BULLET : MD_NUMBER.test(line) ? MD_NUMBER : null;
    if (kind) {
      flush();
      const list = mdEl(kind === MD_NUMBER ? 'ol' : 'ul');
      while (i < lines.length && kind.test(lines[i])) {
        const li = mdEl('li');
        mdInline(li, kind.exec(lines[i])[1]);
        list.append(li);
        i++;
      }
      root.append(list);
      continue;
    }
    if (/^\s*>/.test(line)) {
      flush();
      const q = [];
      while (i < lines.length && /^\s*>/.test(lines[i])) q.push(lines[i++].replace(/^\s*>\s?/, ''));
      const bq = mdEl('blockquote');
      mdInline(bq, q.join('\n'));
      root.append(bq);
      continue;
    }
    if (line.trim() === '') { flush(); i++; continue; }
    para.push(line);
    i++;
  }
  flush();
}

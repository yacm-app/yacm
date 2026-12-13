// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

// The AI chat beside the tabs (Ctrl+Shift+I / Cmd+I). Each terminal tab has
// its own conversation; the model sees what the tab shows and runs commands
// there (app_aichat.go): show commands at once where the group lets AI
// assistants read, anything else after a click on Run here.
import { api, on, state, saveSettings, runtime } from './api.js';
import { h, toast, errMsg, KEY } from './ui.js';
import { aiHooks, tabById, tabName, activate, activeTerminal } from './terms.js';
import { openSettings } from './settings.js';

const W_DEFAULT = 420;
const PROVIDERS = { anthropic: 'Anthropic', openai: 'OpenAI', compatible: 'OpenAI-compatible' };
const EXAMPLES = ['What does this output tell us?', 'Check the interfaces for errors', 'Why is the BGP neighbour not up?'];

/** @typedef {{ role: string, text?: string, callId?: string, name?: string, status?: string, commands?: string[], detail?: string, el?: HTMLElement, dirty?: boolean }} Item */
/** @type {Map<string, { items: Item[], busy: boolean, opened: boolean, draft: string }>} */
const chats = new Map();
/** @type {{ provider: string, model: string, ready: boolean, vaultLocked: boolean } | null} */
let info = null;
let shownId = null;
let width = W_DEFAULT;
/** @type {HTMLElement} */ let panel;
/** @type {HTMLElement} */ let log;
/** @type {HTMLTextAreaElement} */ let input;
/** @type {HTMLButtonElement} */ let sendBtn;
/** @type {HTMLElement} */ let sub;
/** @type {HTMLElement} */ let foot;

const icon = d => h('span', { html: `<svg viewBox="0 0 16 16" aria-hidden="true">${d}</svg>` }).firstElementChild;

function chatFor(id) {
  let c = chats.get(id);
  if (!c) { c = { items: [], busy: false, opened: false, draft: '' }; chats.set(id, c); }
  return c;
}

export function initAI() {
  panel = h('aside', { id: 'ai-panel', class: 'ai-panel', hidden: true, 'aria-label': 'AI chat' });
  const resizer = h('div', { class: 'ai-resizer', role: 'separator', 'aria-orientation': 'vertical', 'aria-label': 'Resize the AI chat', tabindex: 0, title: 'Drag to resize. Double-click to reset.' });
  sub = h('span', { class: 'ai-sub' });
  const head = h('div', { class: 'ai-head' },
    h('div', { class: 'ai-heading' }, h('strong', { text: 'AI chat' }), sub),
    h('button', { class: 'layout-btn', title: 'New chat', 'aria-label': 'New chat', on: { click: newChat } }, icon('<path d="M8 3v10M3 8h10"/>')),
    h('button', { class: 'layout-btn', title: 'AI chat settings', 'aria-label': 'AI chat settings', on: { click: setup } }, icon('<circle cx="8" cy="8" r="2.2"/><path d="M8 1.5v2M8 12.5v2M1.5 8h2M12.5 8h2M3.4 3.4l1.4 1.4M11.2 11.2l1.4 1.4M3.4 12.6l1.4-1.4M11.2 4.8l1.4-1.4"/>')),
    h('button', { class: 'layout-btn', title: `Close (${KEY.ai})`, 'aria-label': 'Close the AI chat', on: { click: () => setOpen(false) } }, icon('<path d="M4 4l8 8M12 4l-8 8"/>')));
  log = h('div', { class: 'ai-log', role: 'log', 'aria-live': 'polite' });
  input = /** @type {HTMLTextAreaElement} */ (h('textarea', { rows: 3, spellcheck: true, 'aria-label': 'Message to the AI', placeholder: 'Ask about this session. Enter sends, Shift+Enter starts a new line.' }));
  input.addEventListener('keydown', e => {
    if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) { e.preventDefault(); send(); }
    if (e.key === 'Escape') { e.preventDefault(); tabById(shownId)?.focus(); }
  });
  input.addEventListener('input', () => { if (shownId) chatFor(shownId).draft = input.value; });
  sendBtn = /** @type {HTMLButtonElement} */ (h('button', { class: 'btn small primary', text: 'Send', on: { click: () => (shownId && chatFor(shownId).busy ? api.AIChatStop(shownId) : send()) } }));
  foot = h('div', { class: 'ai-foot' }, input, h('div', { class: 'ai-foot-row' }, h('span', { class: 'ai-model' }), sendBtn));
  panel.append(resizer, head, log, foot);
  panel.addEventListener('focusin', () => refreshInfo());
  document.getElementById('app').append(panel);
  initResizer(resizer);

  aiHooks.open = (id, quote) => {
    activate(id);
    setOpen(true);
    if (quote) {
      input.value = `${input.value ? input.value.replace(/\s*$/, '\n\n') : ''}About this output:\n\`\`\`\n${quote.replace(/\s+$/, '')}\n\`\`\`\n`;
      chatFor(id).draft = input.value;
    }
    input.focus();
    input.setSelectionRange(input.value.length, input.value.length);
  };
  aiHooks.active = id => { if (!panel.hidden) show(id); };
  aiHooks.closed = id => { chats.delete(id); if (shownId === id) show(null); };
  aiHooks.key = () => {
    if (panel.hidden) { setOpen(true); input.focus(); } else if (!panel.contains(document.activeElement)) input.focus(); else setOpen(false);
  };
  document.getElementById('btn-ai')?.addEventListener('click', () => (panel.hidden ? aiHooks.key() : setOpen(false)));
  on('aichat', event);
}

function setOpen(open) {
  panel.hidden = !open;
  document.getElementById('btn-ai')?.classList.toggle('on', open);
  document.getElementById('app').style.setProperty('--ai-col', open ? `${width}px` : '0px');
  if (open) { refreshInfo(); show(activeTerminal()?.id || null); } else activeTerminal()?.focus();
}

async function refreshInfo() {
  const was = info ? `${info.ready} ${info.vaultLocked}` : '';
  info = await api.AIChatInfo().catch(() => null);
  paintFoot();
  // Only when it changed: a click in the panel must not lose its button.
  if (info && `${info.ready} ${info.vaultLocked}` !== was && shownId && !chatFor(shownId).items.length) renderLog();
}

function paintFoot() {
  const m = /** @type {HTMLElement} */ (foot.querySelector('.ai-model'));
  m.textContent = info?.ready ? `${PROVIDERS[info.provider] || info.provider} · ${info.model}` : '';
  m.title = info?.ready ? 'Settings > Integrations > AI chat' : '';
  const busy = !!(shownId && chatFor(shownId).busy);
  sendBtn.textContent = busy ? 'Stop' : 'Send';
  sendBtn.classList.toggle('primary', !busy);
  sendBtn.disabled = !shownId;
  input.disabled = !shownId;
}

// show puts the conversation of a tab in the panel (null: no terminal tab).
function show(id) {
  const t = id ? tabById(id) : null;
  if (t && t.kind !== 'terminal') id = null;
  if (shownId && shownId !== id && chats.has(shownId)) chatFor(shownId).draft = input.value;
  const changed = shownId !== id;
  shownId = id;
  sub.textContent = id ? tabName(t) : '';
  if (changed) input.value = id ? chatFor(id).draft : '';
  renderLog();
  paintFoot();
}

function renderLog() {
  if (!shownId) {
    log.replaceChildren(h('div', { class: 'ai-empty' }, h('p', { text: 'Open a terminal tab to chat about its session.' })));
    return;
  }
  const c = chatFor(shownId);
  if (!c.items.length) {
    log.replaceChildren(intro());
    return;
  }
  log.replaceChildren(...c.items.map(it => (it.el = it.el && !it.dirty ? it.el : build(it))));
  log.scrollTop = log.scrollHeight;
}

function intro() {
  if (info && !info.ready) {
    return h('div', { class: 'ai-empty' },
      h('p', {}, h('strong', { text: 'Set up the AI chat' })),
      h('p', { text: 'The chat uses your own API key for Anthropic (Claude), OpenAI, or a server with the OpenAI API (GitHub Models, Azure OpenAI, OpenRouter, Ollama, LM Studio …). The key is kept in the vault.' }),
      info.vaultLocked ? h('p', { class: 'hint', text: 'Unlock the vault first: the API key is kept in it.' }) : null,
      h('button', { class: 'btn small primary', text: 'Set up', on: { click: setup } }));
  }
  return h('div', { class: 'ai-empty' },
    h('p', { text: 'Ask about what this session shows. The AI reads the tab and runs commands in it: show commands at once where the group lets AI assistants read (Edit group > AI assistants), any other command only after you click Run. Passwords never reach it; secrets in the output are masked.' }),
    h('div', { class: 'ai-examples' }, ...EXAMPLES.map(x => h('button', { class: 'ai-chip', text: x, on: { click: () => { input.value = x; input.focus(); } } }))));
}

function build(it) {
  it.dirty = false;
  switch (it.role) {
    case 'user': return h('div', { class: 'ai-msg user', text: it.text });
    case 'bot': return h('div', { class: 'ai-msg bot' }, ...md(it.text || ''));
    case 'error': return h('div', { class: 'ai-msg err', text: it.text });
    case 'note': return h('div', { class: 'ai-note', text: it.text });
    case 'tool': return tool(it);
  }
  return h('div');
}

function tool(it) {
  const cmds = it.commands || [];
  if (it.name === 'read_output') {
    return h('div', { class: 'ai-tool' }, h('span', { class: 'ai-tool-dot done' }), h('span', { text: `Read the tab (${it.detail || 'output'})` }));
  }
  if (it.status === 'ask') {
    const answer = run => { api.AIChatApprove(shownId, it.callId, run); it.status = run ? 'running' : 'skipped'; repaint(it); };
    const t = tabById(shownId);
    return h('div', { class: 'ai-ask' },
      h('div', { class: 'ai-ask-title', text: `Run ${cmds.length > 1 ? `these ${cmds.length} commands` : 'this command'} on ${t ? tabName(t) : 'the device'}?` }),
      h('pre', { text: cmds.join('\n') }),
      h('div', { class: 'ai-ask-buttons' },
        h('button', { class: 'btn small primary', text: 'Run', on: { click: () => answer(true) } }),
        h('button', { class: 'btn small', text: 'Skip', on: { click: () => answer(false) } })));
  }
  const label = { running: 'Running', done: 'Ran', skipped: 'Skipped' }[it.status] || 'Ran';
  return h('div', { class: 'ai-tool' }, h('span', { class: `ai-tool-dot ${it.status || ''}` }),
    h('span', { text: `${label} ` }), h('code', { text: cmds.length > 1 ? `${cmds[0]} … (${cmds.length} commands)` : cmds[0] || '' }));
}

function repaint(it) {
  if (!it.el) return;
  const fresh = build(it);
  if (it.el.parentNode === log) it.el.replaceWith(fresh);
  it.el = fresh;
}

const pending = new Set();
function later(tabId, it) {
  it.dirty = true;
  if (tabId !== shownId) return;
  if (pending.has(it)) return;
  pending.add(it);
  requestAnimationFrame(() => {
    pending.delete(it);
    const stick = log.scrollHeight - log.scrollTop - log.clientHeight < 40;
    if (it.el && it.el.parentNode === log) repaint(it); else { it.el = build(it); log.append(it.el); }
    if (stick) log.scrollTop = log.scrollHeight;
  });
}

function add(tabId, c, it) {
  c.items.push(it);
  if (tabId !== shownId) return;
  if (c.items.length === 1) log.replaceChildren();
  it.el = build(it);
  log.append(it.el);
  log.scrollTop = log.scrollHeight;
}

function event(ev) {
  if (!chats.has(ev.tabId)) return;
  const c = chatFor(ev.tabId);
  switch (ev.kind) {
    case 'text': {
      let last = c.items[c.items.length - 1];
      if (!last || last.role !== 'bot') { last = { role: 'bot', text: '' }; add(ev.tabId, c, last); }
      last.text += ev.text;
      later(ev.tabId, last);
      break;
    }
    case 'approve':
    case 'tool': {
      let it = c.items.find(x => x.callId === ev.callId);
      const fields = { name: ev.name || it?.name || 'run_command', commands: ev.commands || it?.commands, detail: ev.detail, status: ev.kind === 'approve' ? 'ask' : ev.status };
      if (!it) { it = { role: 'tool', callId: ev.callId, ...fields }; add(ev.tabId, c, it); } else { Object.assign(it, fields); later(ev.tabId, it); }
      break;
    }
    case 'done':
      c.busy = false;
      if (ev.stopped) add(ev.tabId, c, { role: 'note', text: 'Stopped.' });
      break;
    case 'error':
      c.busy = false;
      add(ev.tabId, c, { role: 'error', text: ev.message });
      break;
  }
  if (ev.tabId === shownId) paintFoot();
}

// screenText is what the tab shows and its recent scrollback.
function screenText(t, n = 300) {
  const buf = t.term.buffer.active;
  const out = [];
  for (let y = Math.max(0, buf.length - n); y < buf.length; y++) out.push(buf.getLine(y)?.translateToString(true) ?? '');
  return out.join('\n');
}

async function send() {
  const id = shownId;
  const text = input.value.trim();
  if (!id || !text) return;
  const c = chatFor(id);
  if (c.busy) return;
  if (!info?.ready) await refreshInfo();
  if (!info?.ready) { renderLog(); toast('Set up the AI chat first.', 'error'); return; }
  const t = tabById(id);
  try {
    if (!c.opened) { await api.AIChatOpen(id, screenText(t)); c.opened = true; }
    c.busy = true;
    add(id, c, { role: 'user', text });
    input.value = c.draft = '';
    paintFoot();
    await api.AIChatSend(id, text);
  } catch (e) {
    c.busy = false;
    add(id, c, { role: 'error', text: errMsg(e) });
    paintFoot();
  }
}

async function newChat() {
  if (!shownId) return;
  await api.AIChatReset(shownId).catch(() => {});
  const c = chatFor(shownId);
  c.items = [];
  c.busy = false;
  renderLog();
  paintFoot();
  input.focus();
}

function setup() {
  openSettings(() => refreshInfo(), 'integrations');
}

function initResizer(r) {
  const clamp = w => Math.round(Math.max(300, Math.min(w, Math.min(1000, window.innerWidth - 520))));
  width = clamp(state.settings.aiChatWidth || W_DEFAULT);
  const set = w => { width = clamp(w); if (!panel.hidden) document.getElementById('app').style.setProperty('--ai-col', `${width}px`); };
  const save = () => saveSettings({ aiChatWidth: width === W_DEFAULT ? 0 : width }).catch(() => {});
  r.addEventListener('pointerdown', e => {
    e.preventDefault();
    r.setPointerCapture(e.pointerId);
    r.classList.add('dragging');
    document.body.classList.add('resizing');
    const startX = e.clientX;
    const startW = panel.getBoundingClientRect().width;
    const move = ev => set(startW - (ev.clientX - startX));
    const up = () => {
      r.removeEventListener('pointermove', move);
      r.classList.remove('dragging');
      document.body.classList.remove('resizing');
      save();
    };
    r.addEventListener('pointermove', move);
    r.addEventListener('pointerup', up, { once: true });
    r.addEventListener('pointercancel', up, { once: true });
  });
  r.addEventListener('dblclick', () => { set(W_DEFAULT); save(); });
  r.addEventListener('keydown', e => {
    if (e.key !== 'ArrowLeft' && e.key !== 'ArrowRight') return;
    e.preventDefault();
    set(width + (e.key === 'ArrowLeft' ? 20 : -20));
    save();
  });
}

// ---- a small, safe Markdown: paragraphs, headings, lists, tables, code ----

const LIST = /^\s*([-*•]|\d+[.)])\s+/;
const TABLE = /^\s*\|.*\|\s*$/;
const FENCE = /^\s*```/;

function md(text) {
  const out = [];
  const lines = text.replace(/\r\n/g, '\n').split('\n');
  let i = 0;
  while (i < lines.length) {
    const l = lines[i];
    if (FENCE.test(l)) {
      const code = [];
      i++;
      while (i < lines.length && !FENCE.test(lines[i])) code.push(lines[i++]);
      i++;
      out.push(codeBlock(code.join('\n')));
      continue;
    }
    if (!l.trim()) { i++; continue; }
    const hd = l.match(/^\s*#{1,4}\s+(.*)/);
    if (hd) { out.push(h('p', { class: 'ai-h' }, inline(hd[1]))); i++; continue; }
    if (LIST.test(l)) {
      const list = h(/^\s*\d/.test(l) ? 'ol' : 'ul');
      while (i < lines.length && LIST.test(lines[i])) list.append(h('li', {}, inline(lines[i++].replace(LIST, ''))));
      out.push(list);
      continue;
    }
    if (TABLE.test(l)) {
      const rows = [];
      while (i < lines.length && TABLE.test(lines[i])) {
        const cells = lines[i++].trim().replace(/^\||\|$/g, '').split('|').map(x => x.trim());
        if (!cells.every(x => /^:?-{2,}:?$/.test(x))) rows.push(cells);
      }
      out.push(h('div', { class: 'ai-table' }, h('table', {}, ...rows.map((r, k) => h('tr', {}, ...r.map(x => h(k ? 'td' : 'th', {}, inline(x))))))));
      continue;
    }
    const para = [];
    while (i < lines.length && lines[i].trim() && !FENCE.test(lines[i]) && !LIST.test(lines[i]) && !TABLE.test(lines[i]) && !/^\s*#{1,4}\s/.test(lines[i])) para.push(lines[i++]);
    out.push(h('p', {}, ...para.flatMap((p, k) => (k ? [h('br'), ...inline(p)] : inline(p)))));
  }
  return out;
}

function inline(s) {
  const out = [];
  const re = /`([^`]+)`|\*\*([^*]+)\*\*/g;
  let last = 0;
  let m;
  while ((m = re.exec(s))) {
    if (m.index > last) out.push(s.slice(last, m.index));
    out.push(m[1] !== undefined ? h('code', { text: m[1] }) : h('strong', { text: m[2] }));
    last = re.lastIndex;
  }
  if (last < s.length) out.push(s.slice(last));
  return out;
}

function codeBlock(code) {
  const lines = code.split('\n').filter(x => x.trim()).length;
  return h('div', { class: 'ai-code' },
    h('pre', { text: code }),
    h('div', { class: 'ai-code-tools' },
      h('button', { class: 'btn small', text: 'Copy', on: { click: () => { runtime.copy(code); toast('Copied.'); } } }),
      h('button', { class: 'btn small', text: 'Insert', title: lines > 1 ? 'Paste into the terminal: each line runs' : 'Put it at the prompt; you press Enter',
        on: { click: () => {
          const t = tabById(shownId);
          if (!t || t.state !== 'connected') { toast('The session is not connected.', 'error'); return; }
          t.paste(lines > 1 ? `${code.replace(/\s+$/, '')}\n` : code.trim());
        } } })));
}

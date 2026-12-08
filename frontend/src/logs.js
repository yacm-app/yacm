// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

// Session logs: the list of the logs YACM wrote (all of them, a session's,
// the sessions' in a folder) and a log in its own tab. A log is read a part
// at a time, so logs of hundreds of MB open at once; one still being
// written grows on screen.
import { api, state, runtime } from './api.js';
import { h, toast, errMsg, contextMenu, openDialog, plural, KEY } from './ui.js';
import { paneShell, addPaneTab, paintPaneLabel, refreshTab, openSession, activate, tabById } from './terms.js';
import { addActivity } from './activity.js';
import { sessionPicker } from './picker.js';
import { fmtBytes } from './files.js';
import { reveal } from './tree.js';

const LH = 18; // line height in px (style.css .log-rows)
const CHUNK = 500; // lines fetched at a time
const MAXH = 4_000_000; // tallest scroll area; longer logs scroll scaled
const SHOW = 3000; // rows in the list

const open = new Map(); // log id or list key -> tab id

export function initLogs() {
  addActivity({
    id: 'btn-logs', label: 'Session logs', order: 45, action: () => openLogList({}),
    icon: '<path d="M6 3.5h9l4 4V20a.5.5 0 0 1-.5.5h-12.5a.5.5 0 0 1-.5-.5V4a.5.5 0 0 1 .5-.5z"/><path d="M14.5 3.5V8h4.5M8.5 11.5h7M8.5 14.5h7M8.5 17.5h4"/>',
  });
}

// ---------- helpers ----------

const esc = s => s.replace(/[&<>"]/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' })[c]);
const zero = iso => !iso || iso.startsWith('0001');
const pad = n => String(n).padStart(2, '0');
function fmtTime(iso) {
  if (zero(iso)) return '';
  const d = new Date(iso);
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
}
function fmtDuration(it) {
  if (it.live) return 'being written';
  if (zero(it.end) || zero(it.start)) return '';
  const s = Math.max(0, Math.round((Date.parse(it.end) - Date.parse(it.start)) / 1000));
  if (s < 60) return `${s} s`;
  if (s < 3600) return `${Math.round(s / 60)} min`;
  return `${Math.floor(s / 3600)} h ${pad(Math.round((s % 3600) / 60))} min`;
}
const sessionLabel = it => it.session || (it.sessionId ? 'Session deleted' : 'Not matched');
const fileName = p => p.split(/[\\/]/).pop();

// The colours of the highlight rules (Settings > Highlighting) as CSS.
const CSS_COLOR = { red: '--c-red', green: '--c-green', yellow: '--c-yellow', blue: '--c-blue', magenta: '--c-purple', cyan: '--c-teal', white: '--text' };
function highlightRules() {
  const out = [];
  for (const r of state.settings.highlightRules || []) {
    if (!r.enabled || !r.pattern) continue;
    let re;
    try { re = new RegExp(r.pattern, 'g' + (r.ignoreCase ? 'i' : '')); } catch { continue; }
    if (re.test('')) continue;
    const v = `var(${CSS_COLOR[(r.color || 'yellow').replace('bright-', '')] || '--c-yellow'})`;
    const style = r.background ? `background:${v};color:var(--bg-term)` : `color:${v}`;
    out.push({ re, style: style + (r.bold || r.color?.startsWith('bright-') ? ';font-weight:600' : '') });
  }
  return out;
}

// paint returns a line as HTML: highlight rules, and what Find looks for
// on top.
function paint(text, rules, find) {
  if (text.length > 20000) text = text.slice(0, 20000) + ' …';
  const marks = [];
  const scan = (re, val) => {
    re.lastIndex = 0;
    for (let m, n = 0; (m = re.exec(text)) && n < 500; n++) {
      if (!m[0]) { re.lastIndex++; continue; }
      marks.push([m.index, m.index + m[0].length, val]);
    }
  };
  for (const r of rules) scan(r.re, `style="${r.style}"`);
  if (find) scan(find, 'class="hit"');
  if (!marks.length) return esc(text);
  const at = new Array(text.length).fill(null);
  for (const [a, b, v] of marks) for (let i = a; i < b; i++) if (v.startsWith('class') || !at[i]) at[i] = v;
  let out = '';
  for (let i = 0; i < text.length;) {
    let j = i + 1;
    while (j < text.length && at[j] === at[i]) j++;
    const part = esc(text.slice(i, j));
    out += at[i] ? `<span ${at[i]}>${part}</span>` : part;
    i = j;
  }
  return out;
}

function findRegExp(q, isRegex, matchCase) {
  if (!q) return null;
  try { return new RegExp(isRegex ? q : q.replace(/[.*+?^${}()|[\]\\]/g, '\\$&'), matchCase ? 'g' : 'gi'); } catch { return null; }
}

async function revealLog(id) { try { await api.SessionLogReveal(id); } catch (e) { toast(errMsg(e), 'error'); } }
async function saveLogAs(id) {
  try { const p = await api.SessionLogSaveAs(id); if (p) toast(`Saved to ${p}`); } catch (e) { toast(errMsg(e), 'error'); }
}
async function copyLog(id) {
  try { await runtime.copy(await api.SessionLogText(id)); toast('The log is on the clipboard.'); } catch (e) { toast(errMsg(e), 'error'); }
}

// matchDialog ties a log (not matched, or of a deleted session) to a session.
function matchDialog(it, done) {
  const pick = sessionPicker({ nodes: () => state.nodes.filter(n => !n.isGroup && n.session && !n.library), label: 'Session' });
  openDialog({
    title: 'Match the log to a session',
    sub: fileName(it.file),
    body: h('div', {}, h('p', { text: 'Its session then lists it with its other logs.' }), pick),
    buttons: [{ label: 'Cancel', value: false }, { label: 'Match', kind: 'primary', value: true, default: true }],
    onClose: async ok => {
      if (!ok || !pick.value) return;
      try { await api.SessionLogMatch(it.id, pick.value); done?.(); } catch (e) { toast(errMsg(e), 'error'); }
    },
  });
}

// ---------- entry points ----------

/** openLogList opens the list of logs: all, of a session or of a folder. */
export function openLogList(filter = {}) {
  const key = `list:${filter.sessionId || ''}:${filter.folderId || ''}`;
  const had = tabById(open.get(key));
  if (had) { activate(had.id); had.refresh(); return had; }
  const t = new LogListTab(filter);
  open.set(key, t.id);
  t.key = key;
  return addPaneTab(t);
}

/** openLogsOf opens the list of logs of a session or a folder. */
export function openLogsOf(n) { return openLogList(n.isGroup ? { folderId: n.id } : { sessionId: n.id }); }

/** openLog opens a log in its own tab. */
export async function openLog(id) {
  const had = tabById(open.get(id));
  if (had) { activate(had.id); return had; }
  const items = await api.SessionLogs({ sessionId: '', folderId: '' });
  const it = items.find(x => x.id === id);
  if (!it) throw new Error('The log is no longer in the list');
  if (it.missing) throw new Error(`The file is gone: ${it.file}`);
  const t = new LogTab(it);
  open.set(id, t.id);
  addPaneTab(t);
  await t.load();
  return t;
}

/** openTabLog opens the log a terminal tab writes. */
export async function openTabLog(tabId) {
  const id = await api.TabLog(tabId);
  if (!id) { toast('This tab writes no log. Turn on "Session log" in the session (Edit > Terminal and logs).'); return; }
  try { await openLog(id); } catch (e) { toast(errMsg(e), 'error'); }
}

// ---------- the list ----------

class LogListTab {
  constructor(filter) {
    this.id = crypto.randomUUID();
    this.kind = 'logs';
    this.filter = filter;
    this.key = '';
    const n = state.byId.get(filter.sessionId || filter.folderId);
    this.node = { id: `logs:${filter.sessionId || filter.folderId || 'all'}`, name: n ? `Logs: ${n.name}` : 'Session logs' };
    this.state = 'connected';
    this.items = [];
    this.hits = null; // log id -> count, after a search inside the logs
    this.searching = false;
    this.sel = '';
    this.loaded = 0;
    /** @type {any} */ this.el = null;
    /** @type {any} */ this.label = null;
    paneShell(this, 'logs-tab');
    this.q = h('input', { type: 'search', class: 'inline-input', placeholder: 'Filter: session, address, user, ticket or file', 'aria-label': 'Filter the logs' });
    this.q.addEventListener('input', () => this.render());
    this.inside = h('input', { type: 'search', class: 'inline-input', placeholder: 'Find text inside the logs', 'aria-label': 'Find text inside the logs' });
    this.inside.addEventListener('keydown', e => { if (e.key === 'Enter') { e.preventDefault(); this.search(); } });
    this.inside.addEventListener('input', () => { if (!this.inside.value && this.hits) { this.hits = null; this.render(); } });
    this.rx = h('input', { type: 'checkbox' });
    this.searchBtn = h('button', { class: 'btn small', text: 'Find', on: { click: () => (this.searching ? api.SessionLogSearchStop() : this.search()) } });
    this.unmatched = h('input', { type: 'checkbox' });
    this.unmatched.addEventListener('change', () => this.render());
    this.note = h('div', { class: 'logs-note' });
    this.body = h('tbody');
    this.table = h('table', { class: 'logs-table', tabIndex: 0 },
      h('thead', {}, h('tr', {}, ...['Started', 'Length', 'Session', 'Address', 'User', 'Ticket', 'Size', ''].map(t => h('th', { text: t })))),
      this.body);
    this.table.addEventListener('keydown', e => this.keys(e));
    this.el.append(h('div', { class: 'logs-bar' },
      this.q,
      filter.sessionId ? null : h('label', { class: 'check inline', title: 'Logs no session is known for: written by YACM before 1.3 and not found by their file name, or of quick connections' }, this.unmatched, h('span', { text: 'Not matched only' })),
      h('span', { class: 'logs-gap' }),
      this.inside,
      h('label', { class: 'check inline', title: 'Regular expression' }, this.rx, h('span', { text: '.*' })),
      this.searchBtn,
      h('button', { class: 'btn small', text: 'Refresh', on: { click: () => this.refresh() } })),
    h('div', { class: 'logs-scroll' }, this.table), this.note);
    this.refresh();
  }

  async refresh() {
    try {
      this.items = await api.SessionLogs({ sessionId: this.filter.sessionId || '', folderId: this.filter.folderId || '' });
      this.loaded = Date.now();
      this.render();
    } catch (e) { this.note.textContent = errMsg(e); }
  }

  shown() {
    const q = this.q.value.trim().toLowerCase();
    return this.items.filter(it => {
      if (this.unmatched.checked && it.sessionId && it.exists) return false;
      if (this.hits && !this.hits.has(it.id)) return false;
      if (!q) return true;
      return [sessionLabel(it), it.host, it.user, it.ticket, it.file, it.computer].some(v => v?.toLowerCase().includes(q));
    });
  }

  render() {
    const all = this.shown();
    const rows = all.slice(0, SHOW);
    if (!rows.some(it => it.id === this.sel)) this.sel = rows[0]?.id || '';
    this.body.replaceChildren(...rows.map(it => {
      const tr = h('tr', { dataset: { id: it.id }, class: [it.id === this.sel ? 'on' : '', it.missing ? 'gone' : ''].filter(Boolean).join(' '), title: it.file },
        h('td', { text: fmtTime(it.start) }),
        h('td', { class: it.live ? 'live' : '', text: fmtDuration(it) }),
        h('td', { class: it.exists ? '' : 'muted', text: sessionLabel(it), title: it.byName ? 'Found by its file name (written before YACM 1.3)' : '' }),
        h('td', { text: it.host || '' }),
        h('td', { text: it.user || '' }),
        h('td', { text: it.ticket || '' }),
        h('td', { class: 'num', text: it.missing ? 'file gone' : fmtBytes(it.size) }),
        h('td', { class: 'num', text: this.hits ? plural(this.hits.get(it.id) || 0, 'line', 'lines') : '' }));
      tr.addEventListener('click', () => this.select(it.id));
      tr.addEventListener('dblclick', () => this.openItem(it));
      tr.addEventListener('contextmenu', e => { e.preventDefault(); this.select(it.id); contextMenu(e.clientX, e.clientY, this.itemMenu(it)); });
      return tr;
    }));
    const n = all.length;
    this.note.textContent = !this.items.length
      ? 'No session logs yet. Sessions write one with "Session log" (Edit > Terminal and logs, or in a folder\'s defaults).'
      : `${plural(n, 'log', 'logs')}${n > SHOW ? `, the newest ${SHOW} shown: narrow with the filter` : ''}${this.hits ? ' with the text' : ''}. Double click opens one; right click for more.`;
    refreshTab(this);
  }

  select(id) {
    this.sel = id;
    this.body.querySelectorAll('tr').forEach(tr => tr.classList.toggle('on', tr.dataset.id === id));
    this.body.querySelector('tr.on')?.scrollIntoView({ block: 'nearest' });
  }

  keys(e) {
    const ids = [...this.body.querySelectorAll('tr')].map(tr => tr.dataset.id);
    const i = ids.indexOf(this.sel);
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') { e.preventDefault(); this.select(ids[Math.max(0, Math.min(ids.length - 1, i + (e.key === 'ArrowDown' ? 1 : -1)))] || ''); }
    const it = this.items.find(x => x.id === this.sel);
    if (e.key === 'Enter' && it) { e.preventDefault(); this.openItem(it); }
  }

  openItem(it) { openLog(it.id).then(t => it.find && t?.showFind(this.inside.value, this.rx.checked)).catch(e => toast(errMsg(e), 'error')); }

  itemMenu(it) {
    const n = it.exists ? state.byId.get(it.sessionId) : null;
    return [
      { label: 'Open', key: 'Enter', action: () => this.openItem(it), disabled: it.missing },
      { label: `Connect to ${n?.name || 'the session'}`, action: () => openSession(it.sessionId), disabled: !n },
      { label: 'Show the session in the list', action: () => reveal(it.sessionId), disabled: !n },
      { label: 'Match to a session…', action: () => matchDialog(it, () => this.refresh()), title: 'For a log no session or the wrong one is known for' },
      '-',
      { label: 'Copy the log', action: () => copyLog(it.id), disabled: it.missing },
      { label: 'Save as…', action: () => saveLogAs(it.id), disabled: it.missing },
      { label: 'Open folder', action: () => revealLog(it.id) },
      { label: 'Copy the file path', action: () => runtime.copy(it.file) },
      '-',
      { label: 'Remove from the list', action: () => this.forget(it), disabled: it.live, title: 'The file stays where it is' },
    ];
  }

  async forget(it) {
    try { await api.SessionLogForget(it.id); this.items = this.items.filter(x => x.id !== it.id); this.render(); } catch (e) { toast(errMsg(e), 'error'); }
  }

  async search() {
    const q = this.inside.value;
    if (!q) { this.hits = null; this.render(); return; }
    this.searching = true;
    this.searchBtn.textContent = 'Stop';
    this.note.textContent = 'Looking inside the logs…';
    try {
      const ids = this.shown().map(it => it.id);
      const hits = await api.SessionLogSearch(q, this.hits ? [...this.hits.keys()] : ids, this.rx.checked, false);
      this.hits = new Map(hits.map(x => [x.id, x.count]));
      for (const it of this.items) it.find = this.hits.has(it.id);
    } catch (e) { toast(errMsg(e), 'error'); }
    this.searching = false;
    this.searchBtn.textContent = 'Find';
    this.render();
  }

  focus() {
    if (Date.now() - this.loaded > 5000) this.refresh();
    (this.q.value ? this.table : this.q).focus();
  }
  fitAndResize() {}
  applyColors() {}
  paintLabel() { paintPaneLabel(this); }
  busy() { return ''; }
  reconnect() { this.refresh(); }
  dispose() {
    if (this.searching) api.SessionLogSearchStop();
    open.delete(this.key);
    this.el.remove();
  }
  menuItems() { return [{ label: 'Refresh', action: () => this.refresh() }]; }
  renderStatus(bar) {
    const f = h('div', { class: 'facts' });
    f.append(h('span', { class: 'fact' }, h('b', { text: 'Logs' }), h('span', { text: String(this.items.length) })));
    const live = this.items.filter(it => it.live).length;
    if (live) f.append(h('span', { class: 'fact' }, h('b', { text: 'Being written' }), h('span', { text: String(live) })));
    bar.append(f, h('div', { class: 'tools' }, h('button', { class: 'text-btn', text: 'Refresh', on: { click: () => this.refresh() } })));
  }
}

// ---------- one log ----------

class LogTab {
  constructor(it) {
    this.id = crypto.randomUUID();
    this.kind = 'log';
    this.it = it;
    const short = sessionLabel(it).split(' / ').pop();
    // Its session's id, so the tab takes the session's colour.
    this.node = { id: it.exists ? it.sessionId : `log:${it.id}`, name: `${short} log ${fmtTime(it.start).slice(5)}`, session: { protocol: it.protocol } };
    this.state = it.live ? 'connected' : 'closed';
    this.lines = 0;
    this.chunks = new Map(); // chunk number -> lines (or a promise of them)
    this.follow = it.live;
    this.hits = []; // lines Find found
    this.cur = -1; // the hit shown
    this.rules = highlightRules();
    /** @type {RegExp|null} */ this.findRe = null;
    /** @type {any} */ this.el = null;
    /** @type {any} */ this.label = null;
    paneShell(this, 'log-tab');
    const n = it.exists ? state.byId.get(it.sessionId) : null;
    this.head = h('div', { class: 'log-head' },
      h('div', { class: 'log-title' },
        h('b', { text: sessionLabel(it) }),
        h('span', { text: [it.host, it.user && `as ${it.user}`, it.ticket && `ticket ${it.ticket}`].filter(Boolean).join(', ') }),
        h('span', { class: 'muted', text: `${fmtTime(it.start)}${it.live ? ', being written' : zero(it.end) ? '' : ` to ${fmtTime(it.end).slice(fmtTime(it.end).slice(0, 10) === fmtTime(it.start).slice(0, 10) ? 11 : 0)}`}` })),
      h('div', { class: 'log-tools' },
        n ? h('button', { class: 'btn small primary', text: 'Connect', title: `Open ${n.name}`, on: { click: () => openSession(n.id) } }) : null,
        h('button', { class: 'btn small', text: 'Find', title: `Find in the log (${KEY.find} or Ctrl+F)`, on: { click: () => this.showFind() } }),
        h('button', { class: 'btn small', text: 'Copy', on: { click: () => copyLog(it.id) } }),
        h('button', { class: 'btn small', text: 'Save as…', on: { click: () => saveLogAs(it.id) } }),
        h('button', { class: 'btn small', text: 'Open folder', on: { click: () => revealLog(it.id) } })));
    this.fq = h('input', { type: 'search', class: 'inline-input', placeholder: 'Find (Enter = next, Shift+Enter = previous)', 'aria-label': 'Find in the log' });
    this.fcase = h('input', { type: 'checkbox' });
    this.frx = h('input', { type: 'checkbox' });
    this.fcount = h('span', { class: 'muted' });
    this.fq.addEventListener('keydown', e => {
      if (e.key === 'Enter') { e.preventDefault(); this.lastQuery === this.findKey() ? this.step(e.shiftKey ? -1 : 1) : this.find(); }
      if (e.key === 'Escape') { e.preventDefault(); this.hideFind(); }
    });
    for (const c of [this.fcase, this.frx]) c.addEventListener('change', () => this.find());
    this.findBar = h('div', { class: 'log-find', hidden: true }, this.fq,
      h('label', { class: 'check inline', title: 'Match case' }, this.fcase, h('span', { text: 'Aa' })),
      h('label', { class: 'check inline', title: 'Regular expression' }, this.frx, h('span', { text: '.*' })),
      this.fcount,
      h('button', { class: 'btn small', text: '↑', title: 'Previous (Shift+Enter)', 'aria-label': 'Previous', on: { click: () => this.step(-1) } }),
      h('button', { class: 'btn small', text: '↓', title: 'Next (Enter)', 'aria-label': 'Next', on: { click: () => this.step(1) } }),
      h('button', { class: 'btn small', text: '×', title: 'Close (Escape)', 'aria-label': 'Close Find', on: { click: () => this.hideFind() } }));
    this.rows = h('div', { class: 'log-rows' });
    this.spacer = h('div', { class: 'log-spacer' });
    this.scroller = h('div', { class: 'log-scroll', tabIndex: 0 }, this.spacer, this.rows);
    this.scroller.addEventListener('scroll', () => {
      // Scrolled away from the end: stop following; back at the end: follow.
      if (this.it.live) this.follow = this.scroller.scrollTop + this.scroller.clientHeight >= this.scroller.scrollHeight - LH;
      this.draw();
    });
    this.el.addEventListener('keydown', e => {
      const mod = e.ctrlKey || e.metaKey;
      if (mod && e.key.toLowerCase() === 'f') { e.preventDefault(); e.stopPropagation(); this.showFind(); }
      if (e.key === 'F3') { e.preventDefault(); this.step(e.shiftKey ? -1 : 1); }
      if (e.target === this.scroller && (e.key === 'End' || e.key === 'Home') && mod) { e.preventDefault(); this.toLine(e.key === 'End' ? this.lines - 1 : 0); }
    });
    this.el.append(this.head, this.findBar, this.scroller);
    this.resize = new ResizeObserver(() => this.layout());
    this.resize.observe(this.scroller);
  }

  async load() {
    try {
      const v = await api.SessionLogOpen(this.it.id);
      this.lines = v.lines;
      this.layout();
      if (this.follow) this.toLine(this.lines - 1);
      refreshTab(this);
      if (v.live) this.timer = setInterval(() => this.grow(), 1000);
    } catch (e) {
      this.state = 'error';
      this.rows.textContent = errMsg(e);
      refreshTab(this);
    }
  }

  // grow follows a log being written.
  async grow() {
    let v;
    try { v = await api.SessionLogOpen(this.it.id); } catch { return; }
    if (v.lines !== this.lines) {
      // The last part fetched may have been short: fetch it again.
      this.chunks.delete(Math.floor(Math.max(0, this.lines - 1) / CHUNK));
      this.chunks.delete(Math.floor(this.lines / CHUNK));
      this.lines = v.lines;
      this.layout();
      if (this.follow) this.toLine(this.lines - 1);
      refreshTab(this);
    }
    if (!v.live) {
      clearInterval(this.timer);
      this.it.live = false;
      this.state = 'closed';
      this.chunks.clear();
      this.draw();
      refreshTab(this);
    }
  }

  // The scroll area is at most MAXH high; a longer log scrolls scaled.
  total() { return this.lines * LH; }
  virtual() { return Math.min(this.total(), MAXH); }
  ratio() {
    const ch = this.scroller.clientHeight;
    const v = this.virtual();
    return v > ch ? Math.max(1, (this.total() - ch) / (v - ch)) : 1;
  }
  layout() {
    this.spacer.style.height = `${this.virtual()}px`;
    this.draw();
  }

  toLine(i, center = false) {
    if (i < 0) return;
    const ch = this.scroller.clientHeight;
    const y = i * LH - (center ? ch / 2 - LH : ch - LH);
    this.scroller.scrollTop = Math.max(0, y) / this.ratio();
    this.draw();
  }

  chunk(c) {
    const have = this.chunks.get(c);
    if (have) return have;
    const p = api.SessionLogLines(this.it.id, c * CHUNK, CHUNK).then(lines => {
      this.chunks.set(c, lines);
      if (this.chunks.size > 60) this.chunks.delete(this.chunks.keys().next().value);
      this.draw();
      return lines;
    }).catch(() => { this.chunks.delete(c); return []; });
    this.chunks.set(c, p);
    return p;
  }

  draw() {
    if (!this.scroller.isConnected || this.el.hidden) return;
    const st = this.scroller.scrollTop;
    const top = st * this.ratio() / LH;
    const first = Math.floor(top);
    const count = Math.ceil(this.scroller.clientHeight / LH) + 2;
    this.rows.style.top = `${st - (top - first) * LH}px`;
    const wide = String(this.lines).length;
    let html = '';
    for (let i = first; i < Math.min(this.lines, first + count); i++) {
      const c = this.chunk(Math.floor(i / CHUNK));
      const text = Array.isArray(c) ? c[i % CHUNK] : undefined;
      const cls = i === this.hits[this.cur] ? ' class="cur"' : '';
      html += `<div${cls}><span class="ln">${String(i + 1).padStart(wide, ' ')}</span>${text === undefined ? '' : paint(text.replace(/[\x00-\x08\x0b-\x1f\x7f]/g, ''), this.rules, this.findRe)}</div>`;
    }
    this.rows.innerHTML = html;
  }

  findKey() { return `${this.fq.value}\x00${this.fcase.checked}\x00${this.frx.checked}`; }

  showFind(q, isRegex) {
    this.findBar.hidden = false;
    if (q !== undefined) { this.fq.value = q; this.frx.checked = !!isRegex; this.find(); }
    this.fq.focus();
    this.fq.select();
  }
  hideFind() {
    this.findBar.hidden = true;
    this.findRe = null;
    this.hits = [];
    this.cur = -1;
    this.lastQuery = '';
    this.draw();
    this.scroller.focus();
  }

  async find() {
    const q = this.fq.value;
    this.lastQuery = this.findKey();
    this.findRe = findRegExp(q, this.frx.checked, this.fcase.checked);
    if (!q) { this.hits = []; this.cur = -1; this.fcount.textContent = ''; this.draw(); return; }
    try {
      this.hits = await api.SessionLogFind(this.it.id, q, this.frx.checked, this.fcase.checked);
    } catch (e) { this.hits = []; this.fcount.textContent = errMsg(e); this.draw(); return; }
    // The first hit at or after the line on screen.
    const here = Math.floor(this.scroller.scrollTop * this.ratio() / LH);
    this.cur = this.hits.length ? Math.max(0, this.hits.findIndex(l => l >= here)) : -1;
    this.show();
  }

  step(d) {
    if (!this.hits.length) { if (this.fq.value) this.find(); return; }
    this.cur = (this.cur + d + this.hits.length) % this.hits.length;
    this.show();
  }

  show() {
    this.fcount.textContent = this.hits.length ? `${this.cur + 1} of ${this.hits.length}${this.hits.length >= 100000 ? '+' : ''}` : 'not found';
    if (this.cur >= 0) { this.follow = false; this.toLine(this.hits[this.cur], true); refreshTab(this); } else this.draw();
  }

  focus() { (this.findBar.hidden ? this.scroller : this.fq).focus(); this.draw(); }
  fitAndResize() { this.draw(); }
  applyColors() { this.rules = highlightRules(); this.draw(); }
  paintLabel() { paintPaneLabel(this); }
  busy() { return ''; }
  reconnect() { this.chunks.clear(); clearInterval(this.timer); this.load(); }
  dispose() {
    clearInterval(this.timer);
    this.resize.disconnect();
    open.delete(this.it.id);
    this.el.remove();
  }
  menuItems() {
    const n = this.it.exists ? state.byId.get(this.it.sessionId) : null;
    return [
      { label: 'Find…', action: () => this.showFind() },
      { label: n ? `Connect to ${n.name}` : 'Connect', action: () => openSession(n.id), disabled: !n },
      { label: n ? `All logs of ${n.name}` : 'All logs', action: () => openLogList(n ? { sessionId: n.id } : {}) },
      '-',
      { label: 'Copy the log', action: () => copyLog(this.it.id) },
      { label: 'Save as…', action: () => saveLogAs(this.it.id) },
      { label: 'Open folder', action: () => revealLog(this.it.id) },
    ];
  }
  renderStatus(bar) {
    const f = h('div', { class: 'facts' });
    const fact = (b, v, title) => f.append(h('span', { class: 'fact', title: title || v }, h('b', { text: b }), h('span', { text: v })));
    fact('Lines', this.lines.toLocaleString());
    fact('Size', fmtBytes(this.it.size));
    if (this.it.live) fact('Status', this.follow ? 'being written, following' : 'being written', 'Scroll to the end to follow it');
    fact('Passwords', this.it.clear ? 'not hidden' : 'hidden', this.it.clear ? 'Written with "Hide passwords and keys in session logs" off (Settings)' : 'Passwords and keys were written as *****');
    fact('File', this.it.file);
    bar.append(f, h('div', { class: 'tools' },
      h('button', { class: 'text-btn', text: 'Find', on: { click: () => this.showFind() } }),
      h('button', { class: 'text-btn', text: 'Open folder', on: { click: () => revealLog(this.it.id) } })));
  }
}

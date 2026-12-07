// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

// Web tabs: the web page of a device. The page is a browser view of the
// system's web engine that the backend (core/app_web.go) lays over the body
// of this tab; this side tells it where the body is and hides it while a
// dialog, a menu or the lock screen is in front (nothing can be drawn over
// it). On Windows and macOS the page opens in the browser for now.
import { api, on, runtime } from './api.js';
import { h, toast, errMsg, icon } from './ui.js';
import { addPaneTab, paneShell, paintPaneLabel, refreshTab, activate, paneOpeners } from './terms.js';

/** @type {Map<string, WebTab>} */
const webTabs = new Map();

// Something YACM draws over the page: then the page hides.
const covered = () => !!document.querySelector('body > .lock, [aria-modal="true"], .menu, .switcher, .toast-wide');

class WebTab {
  constructor(node) {
    this.id = crypto.randomUUID();
    this.kind = 'web';
    this.node = node;
    this.state = 'connecting';
    this.message = '';
    this.summary = '';
    this.alert = null;
    this.waiting = null;
    this.lines = [];
    this.uri = '';
    this.title = '';
    this.loading = false;
    this.placed = '';
    /** @type {any} */ this.el = null;
    /** @type {any} */ this.label = null;
    paneShell(this, 'web-tab');
    const btn = (name, title, action) => h('button', { type: 'button', class: 'icon-btn', title, 'aria-label': title, on: { click: action } }, icon(name));
    this.back = btn('back', 'Back', () => this.nav('back'));
    this.fwd = btn('forward', 'Forward', () => this.nav('forward'));
    this.reload = btn('reload', 'Reload', () => this.nav(this.loading ? 'stop' : 'reload'));
    this.home = btn('home', 'The session’s address', () => this.nav('home'));
    this.address = h('span', { class: 'web-address', title: '' });
    this.fill = h('button', { type: 'button', class: 'btn small', text: 'Fill login', title: 'Type the session’s user name and password into the login form (not submitted)', on: { click: () => this.fillLogin() } });
    this.browser = h('button', { type: 'button', class: 'btn small', text: 'Open in browser', on: { click: () => this.openBrowser() } });
    this.bar = h('div', { class: 'web-bar' }, this.back, this.fwd, this.reload, this.home, this.address, this.fill, this.browser);
    this.body = h('div', { class: 'web-body' });
    this.overlay = h('div', { class: 'files-overlay vnc-overlay' });
    this.body.append(this.overlay);
    this.el.append(this.bar, this.body);
    this.off = [
      on('web:state', s => { if (s.tabId === this.id) this.setState(s); }),
      on('web:error', e => { if (e.tabId === this.id) toast(`${this.node.name}: ${e.error}`, 'error'); }),
    ];
    this.resizeObs = new ResizeObserver(() => schedule());
    this.resizeObs.observe(this.body);
    webTabs.set(this.id, this);
    this.paintBar();
    this.showOverlay();
  }

  // ---- what terms.js calls on every tab ----

  focus() { if (this.state === 'connected') api.WebNavigate(this.id, 'focus').catch(() => {}); }
  fitAndResize() { schedule(); }
  applyColors() {}
  paintLabel() { paintPaneLabel(this); }
  busy() { return ''; }
  log(text) {
    this.lines.push(String(text).replace(/\x1b\[[0-9;]*m/g, ''));
    if (this.lines.length > 8) this.lines.shift();
    if (this.state !== 'connected') this.showOverlay();
  }
  hideOverlay() { this.overlay.hidden = true; this.lines = []; schedule(); }
  showOverlay() {
    this.overlay.hidden = false;
    const st = this.state;
    const msg = st === 'connecting' ? `Opening ${this.node.name}…` : this.message ? `${this.message[0].toUpperCase()}${this.message.slice(1)}.` : 'Closed.';
    this.overlay.replaceChildren(h('div', { class: 'vnc-wait' },
      h('div', { class: 'vnc-wait-head' },
        st === 'connecting' ? h('span', { class: 'spinner', 'aria-hidden': 'true' }) : null,
        h('span', { class: `msg${st === 'error' ? ' error' : ''}`, text: msg })),
      this.lines.length && st !== 'connected' ? h('pre', { class: 'vnc-log', text: this.lines.join('\n') }) : null,
      st === 'connecting' ? null : h('div', { class: 'actions' },
        h('button', { class: 'btn small primary', text: 'Open again', on: { click: () => this.reconnect() } }),
        h('button', { class: 'btn small', text: 'Open in browser', on: { click: () => this.openBrowser() } }))));
    schedule();
  }
  menuItems() {
    const live = this.state === 'connected';
    return [
      { label: 'Open again', action: () => this.reconnect(), disabled: this.state === 'connecting' || live },
      { label: 'Close the page', action: () => api.Disconnect(this.id), disabled: !live },
      '-',
      { label: 'Fill login', action: () => this.fillLogin(), disabled: !live },
      { label: 'Reload', action: () => this.nav('reload'), disabled: !live },
      { label: 'Open in browser', action: () => this.openBrowser() },
    ];
  }
  renderStatus(bar) {
    const f = h('div', { class: 'facts' });
    const fact = (b, v, warn) => f.append(h('span', { class: `fact${warn ? ' cleartext' : ''}`, title: v }, h('b', { text: b }), h('span', { text: v })));
    if (this.state !== 'connected') fact('Status', this.state === 'connecting' ? 'opening…' : this.message || this.state);
    else {
      const [, ...rest] = this.summary.split(' · ');
      const clear = (this.uri || this.summary).startsWith('http:');
      fact('Encryption', clear ? 'none: HTTP sends everything in clear text' : 'TLS (HTTPS)', clear);
      const via = rest.find(x => x.startsWith('through'));
      if (via) fact('Route', via);
    }
    bar.append(f, h('div', { class: 'tools' },
      h('button', { class: 'text-btn', text: 'Fill login', disabled: this.state !== 'connected', on: { click: () => this.fillLogin() } }),
      h('button', { class: 'text-btn', text: 'Open in browser', on: { click: () => this.openBrowser() } })));
  }
  dispose() {
    for (const off of this.off) off?.();
    this.resizeObs.disconnect();
    webTabs.delete(this.id);
    api.CloseTab(this.id).catch(() => {});
    this.el.remove();
  }

  // ---- the toolbar ----

  setState(s) {
    this.uri = s.uri || this.uri;
    this.title = s.title || '';
    this.loading = !!s.loading;
    this.canBack = !!s.back;
    this.canForward = !!s.forward;
    this.paintBar();
  }
  paintBar() {
    const live = this.state === 'connected';
    this.back.disabled = !live || !this.canBack;
    this.fwd.disabled = !live || !this.canForward;
    this.reload.disabled = this.home.disabled = this.fill.disabled = !live;
    this.reload.replaceChildren(icon(this.loading ? 'stop' : 'reload'));
    this.reload.title = this.reload.ariaLabel = this.loading ? 'Stop' : 'Reload';
    this.address.textContent = this.uri || '';
    this.address.title = this.title ? `${this.title}\n${this.uri}` : this.uri;
    this.el.classList.toggle('loading', this.loading);
  }
  nav(action) { api.WebNavigate(this.id, action).catch(e => toast(errMsg(e), 'error')); }
  async fillLogin() {
    try { await api.WebFill(this.id); } catch (e) { toast(errMsg(e), 'error'); }
  }
  async openBrowser() {
    try { runtime.openURL(this.uri || await api.WebURL(this.node.id)); } catch (e) { toast(errMsg(e), 'error'); }
  }

  async connect(approve = false) {
    this.state = 'connecting';
    this.message = '';
    this.summary = '';
    this.lines = [];
    this.placed = '';
    this.showOverlay();
    this.paintBar();
    refreshTab(this);
    try {
      await api.Connect({ nodeId: this.node.id, tabId: this.id, cols: 0, rows: 0, width: 0, height: 0, approveBefore: approve, quick: '', ticket: '' });
    } catch (e) {
      this.state = 'error';
      this.message = errMsg(e);
      this.showOverlay();
      refreshTab(this);
    }
  }
  reconnect() { if (this.state !== 'connecting' && this.state !== 'connected') this.connect(); }

  // place tells the backend where the page goes, when that changed.
  place() {
    const r = this.body.getBoundingClientRect();
    const shown = this.state === 'connected' && !this.el.hidden && this.body.offsetParent !== null && r.width > 0 && r.height > 0 && !covered();
    const key = shown ? `${Math.round(r.left)},${Math.round(r.top)},${Math.round(r.width)},${Math.round(r.height)}` : 'hidden';
    if (key === this.placed) return;
    this.placed = key;
    this.el.classList.toggle('web-covered', !shown && this.state === 'connected');
    api.WebPlace(this.id, Math.round(r.left), Math.round(r.top), Math.round(r.width), Math.round(r.height), shown).catch(() => { this.placed = ''; });
  }
}

// One pass over the web tabs on the next frame after anything that can move
// or cover them.
let queued = false;
function schedule() {
  if (queued || !webTabs.size) return;
  queued = true;
  requestAnimationFrame(() => { queued = false; for (const t of webTabs.values()) t.place(); });
}
new MutationObserver(() => schedule()).observe(document.body, { childList: true, subtree: true, attributes: true, attributeFilter: ['hidden', 'class', 'style'] });
window.addEventListener('resize', schedule);
setInterval(schedule, 500);

on('tab:status', st => {
  const t = webTabs.get(st.tabId);
  if (!t) return;
  // terms.js has set the state; the page shows once connected.
  queueMicrotask(() => { t.placed = ''; t.paintBar(); schedule(); });
});

/** openWeb opens a web tab for a session. @param {any} node @param {{ after?: string, approve?: boolean }} [opts] */
async function openWeb(node, { after, approve } = {}) {
  const t = new WebTab(node);
  addPaneTab(t, after);
  activate(t.id);
  await t.connect(!!approve);
  return t.id;
}

paneOpeners.web = openWeb;

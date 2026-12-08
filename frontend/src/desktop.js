// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

// Desktop tabs (VNC and RDP): the remote desktop on a canvas. The backend
// (core/app_desktop.go) speaks the protocol and sends the changed parts of
// the screen as PNG pictures; this side draws them and sends the mouse and
// the keys (the KeyboardEvent.code for RDP, the X11 keysym for VNC).
import { api, on, runtime } from './api.js';
import { h, toast, errMsg, contextMenu, IS_MAC } from './ui.js';
import { addPaneTab, paneShell, paintPaneLabel, refreshTab, activate, paneOpeners } from './terms.js';

// Keys that are not characters, by KeyboardEvent.key.
const KEYSYMS = {
  Backspace: 0xff08, Tab: 0xff09, Enter: 0xff0d, Escape: 0xff1b, Delete: 0xffff,
  Home: 0xff50, ArrowLeft: 0xff51, ArrowUp: 0xff52, ArrowRight: 0xff53, ArrowDown: 0xff54,
  PageUp: 0xff55, PageDown: 0xff56, End: 0xff57, Insert: 0xff63, ContextMenu: 0xff67,
  PrintScreen: 0xff61, Pause: 0xff13, ScrollLock: 0xff14, NumLock: 0xff7f, CapsLock: 0xffe5,
  AltGraph: 0xfe03,
};
// Modifiers by KeyboardEvent.code (left and right differ).
const MODIFIERS = {
  ShiftLeft: 0xffe1, ShiftRight: 0xffe2, ControlLeft: 0xffe3, ControlRight: 0xffe4,
  AltLeft: 0xffe9, AltRight: 0xffea, MetaLeft: 0xffeb, MetaRight: 0xffec, OSLeft: 0xffeb, OSRight: 0xffec,
};

/** keysymOf gives the X11 keysym of a key event, or 0. @param {KeyboardEvent} e */
export function keysymOf(e) {
  if (MODIFIERS[e.code]) return e.key === 'AltGraph' ? 0xfe03 : MODIFIERS[e.code];
  if (KEYSYMS[e.key]) return KEYSYMS[e.key];
  const f = /^F([1-9]|1[0-9]|2[0-4])$/.exec(e.key);
  if (f) return 0xffbe + Number(f[1]) - 1;
  const cp = [...e.key];
  if (cp.length !== 1) return 0; // Dead, Unidentified, Process…
  const c = cp[0].codePointAt(0);
  if ((c >= 0x20 && c <= 0x7e) || (c >= 0xa0 && c <= 0xff)) return c;
  return 0x01000000 | c;
}

// DOM buttons (1 left, 2 right, 4 middle) to VNC (1 left, 2 middle, 4 right).
const vncButtons = b => (b & 1) | ((b & 4) >> 1) | ((b & 2) << 1);

class DesktopTab {
  constructor(node) {
    this.id = crypto.randomUUID();
    this.kind = node.session?.protocol === 'rdp' ? 'rdp' : 'vnc';
    this.opts = (this.kind === 'rdp' ? node.session?.rdp : node.session?.vnc) || {};
    this.node = node;
    this.state = 'connecting';
    this.message = '';
    this.summary = '';
    this.alert = null;
    this.waiting = null;
    this.width = 0;
    this.height = 0;
    this.lines = [];
    this.scale = this.opts.scale || 'fit';
    this.viewOnly = !!this.opts.viewOnly;
    this.lastClip = null;
    this.locks = 0;
    this.pressed = new Map(); // code → keysym, to release what was pressed
    this.buttons = 0;
    this.drawing = Promise.resolve();
    /** @type {any} */ this.el = null;
    /** @type {any} */ this.label = null;
    paneShell(this, 'vnc-tab desktop-tab');
    this.canvas = h('canvas', { class: 'vnc-screen', tabindex: '0', 'aria-label': `Remote desktop of ${node.name}` });
    this.ctx = this.canvas.getContext('2d');
    this.body = h('div', { class: `vnc-body ${this.scale === 'none' ? 'own-size' : 'fit'}` }, this.canvas);
    this.overlay = h('div', { class: 'files-overlay vnc-overlay' });
    this.el.append(this.body, this.overlay);
    this.input();
    this.off = [
      on('desktop:frame', f => { if (f.tabId === this.id) this.drawing = this.drawing.then(() => this.draw(f)); }),
      on('desktop:clipboard', c => { if (c.tabId === this.id && c.text) { this.lastClip = c.text; runtime.copy(c.text); } }),
      on('desktop:bell', b => { if (b.tabId === this.id && this.state === 'connected') this.flash(); }),
      on('desktop:cursor', c => { if (c.tabId === this.id) this.setCursor(c); }),
    ];
    this.resizeObs = new ResizeObserver(() => this.fitAndResize());
    this.resizeObs.observe(this.body);
    this.showOverlay();
  }

  // ---- what terms.js calls on every tab ----

  focus() { this.canvas.focus(); }
  fitAndResize() {
    if (!this.width || this.scale !== 'fit') { this.canvas.style.width = this.canvas.style.height = ''; return; }
    const bw = this.body.clientWidth, bh = this.body.clientHeight;
    if (!bw || !bh) return;
    const k = Math.min(bw / this.width, bh / this.height, 1);
    this.canvas.style.width = `${Math.floor(this.width * k)}px`;
    this.canvas.style.height = `${Math.floor(this.height * k)}px`;
  }
  applyColors() {}
  paintLabel() { paintPaneLabel(this); }
  busy() { return ''; }

  // tab:status and tab:log from the backend go through terms.js, which
  // calls these.
  log(text) {
    this.lines.push(String(text).replace(/\x1b\[[0-9;]*m/g, ''));
    if (this.lines.length > 8) this.lines.shift();
    if (this.state !== 'connected') this.showOverlay();
  }
  hideOverlay() { this.overlay.hidden = true; this.lines = []; this.fitAndResize(); this.focus(); }
  showOverlay() {
    this.releaseAll();
    this.overlay.hidden = false;
    const st = this.state;
    const msg = st === 'connecting' ? `Connecting to ${this.node.name}…` : this.message ? `${this.message[0].toUpperCase()}${this.message.slice(1)}.` : 'Disconnected.';
    this.overlay.replaceChildren(h('div', { class: 'vnc-wait' },
      h('div', { class: 'vnc-wait-head' },
        st === 'connecting' ? h('span', { class: 'spinner', 'aria-hidden': 'true' }) : null,
        h('span', { class: `msg${st === 'error' ? ' error' : ''}`, text: msg })),
      this.lines.length && st !== 'connected' ? h('pre', { class: 'vnc-log', text: this.lines.join('\n') }) : null,
      st === 'connecting' ? null : h('button', { class: 'btn small primary', text: 'Reconnect', on: { click: () => this.reconnect() } })));
  }

  async connect(approve = false) {
    this.state = 'connecting';
    this.message = '';
    this.summary = '';
    this.lines = [];
    this.showOverlay();
    refreshTab(this);
    try {
      // RDP makes the desktop the size of the tab.
      const width = Math.max(640, Math.round(this.body.clientWidth || 1024));
      const height = Math.max(480, Math.round(this.body.clientHeight || 768));
      await api.Connect({ nodeId: this.node.id, tabId: this.id, cols: 0, rows: 0, width, height, approveBefore: approve, quick: '', ticket: '' });
    } catch (e) {
      this.state = 'error';
      this.message = errMsg(e);
      this.showOverlay();
      refreshTab(this);
    }
  }

  reconnect() { if (this.state !== 'connecting' && this.state !== 'connected') this.connect(); }

  dispose() {
    this.releaseAll();
    for (const off of this.off) off?.();
    this.resizeObs.disconnect();
    api.CloseTab(this.id).catch(() => {});
    this.el.remove();
  }

  menuItems() {
    const on = this.state === 'connected';
    return [
      { label: 'Reconnect', action: () => this.reconnect(), disabled: this.state === 'connecting' || on },
      { label: 'Disconnect', action: () => api.Disconnect(this.id), disabled: !on },
      '-',
      ...this.sendItems(),
      '-',
      { label: this.scale === 'fit' ? 'Show at its own size' : 'Fit the tab', action: () => this.toggleScale() },
      { label: 'Refresh the screen', action: () => api.DesktopRefresh(this.id), disabled: !on },
    ];
  }

  sendItems() {
    const off = this.state !== 'connected' || this.viewOnly;
    return [
      { label: 'Send Ctrl+Alt+Del', action: () => this.combo([['ControlLeft', 0xffe3], ['AltLeft', 0xffe9], ['Delete', 0xffff]]), disabled: off },
      { label: 'Send the Windows key', action: () => this.combo([['MetaLeft', 0xffeb]]), disabled: off },
      { label: 'Send the clipboard to the remote clipboard', action: () => this.sendClipboard(), disabled: off },
      { label: 'Type the clipboard', title: 'For login screens and other fields the remote clipboard does not reach', action: () => this.typeClipboard(), disabled: off },
    ];
  }

  renderStatus(bar) {
    const f = h('div', { class: 'facts' });
    const fact = (b, v, title, warn) => f.append(h('span', { class: `fact${warn ? ' cleartext' : ''}`, title: title || v }, h('b', { text: b }), h('span', { text: v })));
    if (this.state !== 'connected') fact('Status', this.state === 'connecting' ? 'connecting…' : this.message || this.state);
    else if (this.kind === 'rdp') {
      const [ver, login, ...rest] = this.summary.split(' · ');
      fact('Protocol', ver || 'RDP');
      if (login) fact('Login', login);
      fact('Encryption', 'TLS');
      if (rest.includes('no clipboard')) fact('Clipboard', 'refused by the server');
      const via = rest.find(x => x.startsWith('through'));
      if (via) fact('Route', via);
      if (this.width) fact('Screen', `${this.width} × ${this.height}`);
    } else {
      const [ver, login, ...rest] = this.summary.split(' · ');
      fact('Protocol', ver || 'VNC');
      if (login) fact('Login', login);
      const clear = rest.includes('no encryption');
      const via = rest.find(x => x.startsWith('through'));
      const tls = (login || '').startsWith('TLS');
      fact('Encryption', tls ? 'TLS (VeNCrypt, the server\'s certificate)' : via?.startsWith('through jump host') ? `SSH up to the jump host${clear ? ', clear text after it' : ''}` : clear ? 'none: VNC sends the screen and keys in clear text' : 'by the server', '', clear && !via);
      if (this.width) fact('Screen', `${this.width} × ${this.height}`);
      if (this.viewOnly) fact('Control', 'view only');
    }
    const more = h('button', { class: 'text-btn', text: 'Send', title: 'Keys and the clipboard', on: { click: e => { const r = e.currentTarget.getBoundingClientRect(); contextMenu(r.left, r.top - 4, this.sendItems()); } } });
    more.disabled = this.state !== 'connected' || this.viewOnly;
    bar.append(f, h('div', { class: 'tools' },
      more,
      h('button', { class: 'text-btn', text: this.scale === 'fit' ? 'Own size' : 'Fit', title: this.scale === 'fit' ? 'Show the desktop at its own size, with scroll bars' : 'Shrink the desktop to the tab', on: { click: () => this.toggleScale() } }),
      h('button', { class: 'text-btn', text: 'Reconnect', on: { click: () => this.reconnect() } })));
  }

  // ---- the picture ----

  async draw(f) {
    try {
      if (f.width !== this.width || f.height !== this.height) {
        this.width = f.width;
        this.height = f.height;
        this.canvas.width = f.width;
        this.canvas.height = f.height;
        this.fitAndResize();
        refreshTab(this);
        if (document.activeElement === this.canvas) this.focused();
      }
      for (const r of f.rects || []) {
        const bin = atob(r.png);
        const bytes = new Uint8Array(bin.length);
        for (let i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);
        const bmp = await createImageBitmap(new Blob([bytes], { type: 'image/png' }));
        this.ctx.drawImage(bmp, r.x, r.y);
        bmp.close?.();
      }
    } catch { /* a broken picture: the next one repaints */ }
    api.DesktopDrawn(this.id).catch(() => {});
  }

  toggleScale() {
    this.scale = this.scale === 'fit' ? 'none' : 'fit';
    this.body.className = `vnc-body ${this.scale === 'none' ? 'own-size' : 'fit'}`;
    this.fitAndResize();
    refreshTab(this);
  }

  // setCursor shows the remote pointer's shape (RDP draws no pointer into
  // the picture).
  setCursor(c) {
    this.canvas.style.cursor = c.hidden ? 'none' : c.png ? `url(data:image/png;base64,${c.png}) ${c.x} ${c.y}, default` : 'default';
  }

  flash() {
    this.el.classList.remove('vnc-bell');
    void this.el.offsetWidth;
    this.el.classList.add('vnc-bell');
  }

  note(text) { toast(text, 'info', 2000); }

  // ---- input ----

  /** point turns a mouse event into a position on the remote screen. @param {MouseEvent} e */
  point(e) {
    const r = this.canvas.getBoundingClientRect();
    const x = Math.round((e.clientX - r.left) * this.width / (r.width || 1));
    const y = Math.round((e.clientY - r.top) * this.height / (r.height || 1));
    return [Math.max(0, Math.min(this.width - 1, x)), Math.max(0, Math.min(this.height - 1, y))];
  }

  live() { return this.state === 'connected' && !this.viewOnly && this.width > 0; }

  input() {
    const c = this.canvas;
    let move = null;
    let raf = 0;
    const send = (x, y, b) => api.DesktopPointer(this.id, x, y, b).catch(() => {});
    c.addEventListener('mousemove', e => {
      if (!this.live()) return;
      move = this.point(e);
      if (raf) return;
      raf = requestAnimationFrame(() => { raf = 0; if (move) send(move[0], move[1], this.buttons); move = null; });
    });
    const button = e => {
      if (!this.live()) return;
      e.preventDefault();
      if (e.type === 'mousedown') this.focus();
      this.buttons = vncButtons(e.buttons);
      const [x, y] = this.point(e);
      move = null;
      send(x, y, this.buttons);
    };
    c.addEventListener('mousedown', button);
    c.addEventListener('mouseup', button);
    c.addEventListener('contextmenu', e => { if (this.live()) e.preventDefault(); });
    c.addEventListener('wheel', e => {
      if (!this.live() || !e.deltaY) return;
      e.preventDefault();
      const [x, y] = this.point(e);
      const b = e.deltaY < 0 ? 8 : 16;
      const n = Math.min(5, Math.max(1, Math.round(Math.abs(e.deltaY) / 60)));
      for (let i = 0; i < n; i++) { send(x, y, this.buttons | b); send(x, y, this.buttons); }
    }, { passive: false });
    c.addEventListener('keydown', e => {
      // Shortcuts of YACM itself (handled first, they prevent the default).
      if (e.defaultPrevented || !this.live()) return;
      this.locks = (e.getModifierState('ScrollLock') ? 1 : 0) | (e.getModifierState('NumLock') ? 2 : 0) | (e.getModifierState('CapsLock') ? 4 : 0);
      const ks = keysymOf(e);
      if (!ks && !(this.kind === 'rdp' && e.code)) return;
      e.preventDefault();
      this.pressed.set(e.code || e.key, ks);
      api.DesktopKey(this.id, e.code || '', ks, true).catch(() => {});
    });
    c.addEventListener('keyup', e => {
      const k = e.code || e.key;
      const ks = this.pressed.get(k);
      if (ks === undefined) return;
      e.preventDefault();
      this.pressed.delete(k);
      if (this.state === 'connected') api.DesktopKey(this.id, e.code || '', ks, false).catch(() => {});
    });
    c.addEventListener('blur', () => this.releaseAll());
    c.addEventListener('focus', () => this.focused());
  }

  // releaseAll lets go of keys and buttons still held (the window lost the
  // focus with Alt down, say).
  releaseAll() {
    if (this.state === 'connected') {
      for (const [k, ks] of this.pressed) api.DesktopKey(this.id, k, ks, false).catch(() => {});
    }
    this.pressed.clear();
    this.buttons = 0;
  }

  /** combo presses keys together: [code, keysym] each. @param {[string, number][]} keys */
  async combo(keys) {
    if (!this.live()) return;
    for (const [c, k] of keys) await api.DesktopKey(this.id, c, k, true);
    for (const [c, k] of [...keys].reverse()) await api.DesktopKey(this.id, c, k, false);
    this.focus();
  }

  // focused: the lock keys of the remote desktop follow this computer's,
  // and RDP gets this computer's clipboard (as Remote Desktop does).
  async focused() {
    if (!this.live() || this.kind !== 'rdp') return;
    api.DesktopSync(this.id, this.locks).catch(() => {});
    if (this.opts.noClipboard) return;
    try {
      const text = await runtime.paste();
      if (text && text !== this.lastClip) { this.lastClip = text; await api.DesktopClipboard(this.id, text); }
    } catch { /* no clipboard access */ }
  }

  async sendClipboard() {
    try {
      const text = await runtime.paste();
      if (!text) { this.note('The clipboard is empty'); return; }
      await api.DesktopClipboard(this.id, text);
      this.note(`Paste with ${IS_MAC ? 'Cmd' : 'Ctrl'}+V on the remote desktop`);
    } catch (e) { toast(errMsg(e), 'error'); }
    this.focus();
  }

  async typeClipboard() {
    try {
      const text = await runtime.paste();
      if (!text) { this.note('The clipboard is empty'); return; }
      if (text.length > 2000) { toast('The clipboard holds more than 2000 characters: send it to the remote clipboard instead.', 'error'); return; }
      await api.Write(this.id, text);
    } catch (e) { toast(errMsg(e), 'error'); }
    this.focus();
  }
}

/** openDesktop opens a VNC or RDP tab for a session. @param {any} node @param {{ after?: string, approve?: boolean }} [opts] */
async function openDesktop(node, { after, approve } = {}) {
  const t = new DesktopTab(node);
  addPaneTab(t, after);
  activate(t.id);
  await t.connect(!!approve);
  return t.id;
}

paneOpeners.vnc = openDesktop;
paneOpeners.rdp = openDesktop;

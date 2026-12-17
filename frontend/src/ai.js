// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

// The AI panel beside the tabs (Ctrl+Shift+I / Cmd+I, or the AI button on
// the left). Chat: each terminal tab has its own conversation; the model sees
// what the tab shows and runs commands there (app_aichat.go) as far as
// "AI assistants may run" allows, the same as for agents: nothing, show
// commands only, or show commands at once and the rest after a click on Run. Agents: agent programs (Claude Code, Codex …) run in
// the panel itself (startHostedAgent), one of each kind, each in a tab of
// the panel's header beside Chat; + starts one. They work on the session
// the user looks at, and Open as tab moves one into a tab beside the
// session.
import { api, on, state, saveSettings, runtime } from './api.js';
import { h, toast, errMsg, KEY, contextMenu, confirmDialog, openDialog } from './ui.js';
import { aiHooks, tabById, tabName, activate, activeTerminal, startHostedAgent, stopHosted, tabFromHosted } from './terms.js';
import { openSettings } from './settings.js';
import { addActivity } from './activity.js';

const W_DEFAULT = 420;
const KINDS = { anthropic: 'Anthropic', openai: 'OpenAI', compatible: 'OpenAI-compatible' };
/** @param {{ name?: string, kind: string }} p */
export const providerName = p => p.name || KINDS[p.kind] || p.kind;
const EXAMPLES = ['What does this output tell us?', 'Check the interfaces for errors', 'Why is the BGP neighbour not up?'];

/** @typedef {{ role: string, text?: string, callId?: string, name?: string, status?: string, commands?: string[], detail?: string, el?: HTMLElement, dirty?: boolean, model?: string, streaming?: boolean, access?: string, nodeId?: string }} Item */
/** @type {Map<string, { items: Item[], busy: boolean, opened: boolean, draft: string, provider: string, model: string, sentWith: string }>} */
const chats = new Map();
/** @typedef {{ id: string, kind: string, name?: string, url?: string, models?: string[] }} Provider */
/** @type {{ providers: Provider[], keys: Record<string, boolean>, provider: string, model: string, ready: boolean, vaultLocked: boolean } | null} */
let info = null;
let shownId = null;
let focusId = null; // the session tab the user looks at last (AIFocus)
/** @type {{ id: string, name: string, path: string, install: string, company: string, models: string[], canModel: boolean }[]} */
let agents = [];
let mode = 'chat'; // 'chat', 'agent' (the list of agents) or 'run:<agent>'
let agentPick = ''; // the agent the Agent side starts
// runs: the agents running in the panel, one of each kind, in the order
// they started; host holds the agent's terminal, ended is why it stopped.
/** @typedef {{ tab: any, agent: string, name: string, model: string, company: string, ended: string, host: HTMLElement }} AgentRun */
/** @type {Map<string, AgentRun>} */
const runs = new Map();
// The panel shows 'chat', 'agent' (the list of agents, to start one) or
// 'run:<agent>' (that agent).
const currentRun = () => (mode.startsWith('run:') ? runs.get(mode.slice(4)) || null : null);
let width = W_DEFAULT;
/** @type {HTMLElement} */ let panel;
/** @type {HTMLElement} */ let log;
/** @type {HTMLTextAreaElement} */ let input;
/** @type {HTMLButtonElement} */ let sendBtn;
/** @type {HTMLElement} */ let sub;
/** @type {HTMLElement} */ let foot;
/** @type {HTMLElement} */ let agentBox;
/** @type {HTMLElement} */ let agentFoot;
/** @type {HTMLElement} */ let agentArea; // the running agents' terminals
/** @type {HTMLElement} */ let seg; // Chat, the agents, +
/** @type {HTMLElement} */ let dataLine;
/** @type {HTMLButtonElement} */ let newBtn;

// icon draws one of the panel's buttons from fixed SVG paths.
const icon = d => {
  const box = document.createElement('span');
  box.innerHTML = `<svg viewBox="0 0 16 16" aria-hidden="true">${d}</svg>`;
  return box.firstElementChild;
};

// isAgent: an AI agent's own tab (Open as tab, or Clone of one).
const isAgent = t => !!(t?.agent || t?.node?.agent);

function chatFor(id) {
  let c = chats.get(id);
  if (!c) { c = { items: [], busy: false, opened: false, draft: '', provider: '', model: '', sentWith: '' }; chats.set(id, c); }
  return c;
}

// usable providers have a key (or need none) and models to choose from.
const usable = p => (info?.keys?.[p.id] || p.kind === 'compatible') && (p.models || []).length > 0;

// choice is the provider and model a tab's chat uses: its own choice while
// that provider is still set up, else the default.
function choice(c) {
  const ps = info?.providers || [];
  const own = ps.find(p => p.id === c.provider && usable(p));
  if (own && c.model) return { p: own, model: c.model };
  const def = ps.find(p => p.id === info?.provider);
  return def && info?.model ? { p: def, model: info.model } : null;
}

export function initAI() {
  panel = h('aside', { id: 'ai-panel', class: 'ai-panel', hidden: true, 'aria-label': 'AI chat' });
  const resizer = h('div', { class: 'ai-resizer', role: 'separator', 'aria-orientation': 'vertical', 'aria-label': 'Resize the AI chat', tabindex: 0, title: 'Drag to resize. Double-click to reset.' });
  sub = h('span', { class: 'ai-sub' });
  seg = h('div', { class: 'ai-seg', role: 'tablist', 'aria-label': 'Chat or agents' });
  newBtn = /** @type {HTMLButtonElement} */ (h('button', { class: 'layout-btn', title: 'New chat', 'aria-label': 'New chat', on: { click: newChat } }, icon('<path d="M8 3v10M3 8h10"/>')));
  const head = h('div', { class: 'ai-head' },
    h('div', { class: 'ai-heading' }, seg, sub),
    newBtn,
    h('button', { class: 'layout-btn', title: 'AI settings', 'aria-label': 'AI settings', on: { click: setup } }, icon('<circle cx="8" cy="8" r="2.2"/><path d="M8 1.5v2M8 12.5v2M1.5 8h2M12.5 8h2M3.4 3.4l1.4 1.4M11.2 11.2l1.4 1.4M3.4 12.6l1.4-1.4M11.2 4.8l1.4-1.4"/>')),
    h('button', { class: 'layout-btn', title: `Close (${KEY.ai})`, 'aria-label': 'Close the AI panel', on: { click: () => setOpen(false) } }, icon('<path d="M4 4l8 8M12 4l-8 8"/>')));
  log = h('div', { class: 'ai-log', role: 'log', 'aria-live': 'polite' });
  // Right click: copy the selected text, or the whole message.
  log.addEventListener('contextmenu', e => {
    const at = /** @type {Element} */ (e.target);
    const msg = /** @type {HTMLElement | null} */ (at.closest?.('.ai-msg'));
    const code = /** @type {HTMLElement | null} */ (at.closest?.('.ai-code, pre'));
    const pre = code?.matches('pre') ? code : code?.querySelector('pre');
    const sel = String(window.getSelection() || '');
    if (!msg && !pre && !sel.trim()) return;
    e.preventDefault();
    contextMenu(e.clientX, e.clientY, [
      { label: 'Copy', action: () => runtime.copy(sel), disabled: !sel.trim() },
      ...(pre ? [{ label: 'Copy code', action: () => runtime.copy(pre.textContent || '') }] : []),
      ...(msg ? [{ label: 'Copy message', action: () => runtime.copy(msgText(msg)) }] : []),
      ...(msg?.classList.contains('bot') ? [{ label: 'Report this reply…', action: () => reportReply(msg) }] : []),
    ]);
  });
  input = /** @type {HTMLTextAreaElement} */ (h('textarea', { rows: 3, spellcheck: true, 'aria-label': 'Message to the AI', placeholder: 'Ask about this session. Enter sends, Shift+Enter starts a new line.' }));
  input.addEventListener('keydown', e => {
    if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) { e.preventDefault(); send(); }
    if (e.key === 'Escape') { e.preventDefault(); tabById(shownId)?.focus(); }
  });
  input.addEventListener('input', () => { if (shownId) chatFor(shownId).draft = input.value; });
  sendBtn = /** @type {HTMLButtonElement} */ (h('button', { class: 'btn small primary', text: 'Send', on: { click: () => (shownId && chatFor(shownId).busy ? api.AIChatStop(shownId) : send()) } }));
  const modelBtn = h('button', { class: 'ai-model', 'aria-haspopup': 'menu', title: 'Choose the provider and model', on: { click: () => modelMenu(modelBtn) } });
  dataLine = h('div', { class: 'ai-data' });
  foot = h('div', { class: 'ai-foot' }, input, h('div', { class: 'ai-foot-row' }, modelBtn, sendBtn), dataLine);
  agentBox = h('div', { class: 'ai-log ai-agents-box', hidden: true });
  agentFoot = h('div', { class: 'ai-foot', hidden: true });
  agentArea = h('div', { class: 'ai-agent-area', hidden: true });
  panel.append(resizer, head, log, agentBox, agentArea, foot, agentFoot);
  panel.addEventListener('focusin', () => refreshInfo());
  document.getElementById('app').append(panel);
  initResizer(resizer);

  aiHooks.open = (id, quote) => {
    activate(id);
    if (quote && mode !== 'chat') setMode('chat');
    setOpen(true);
    if (quote) {
      input.value = `${input.value ? input.value.replace(/\s*$/, '\n\n') : ''}About this output:\n\`\`\`\n${quote.replace(/\s+$/, '')}\n\`\`\`\n`;
      chatFor(id).draft = input.value;
    }
    focusPanel();
    if (mode === 'chat') input.setSelectionRange(input.value.length, input.value.length);
  };
  aiHooks.active = id => {
    const t = id ? tabById(id) : null;
    // An agent's own tab is not what the agent should work on: the
    // session beside it stays the one in focus.
    if (t && t.kind === 'terminal' && !isAgent(t) && id !== focusId) {
      focusId = id;
      api.AIFocus(id).catch(() => {});
    }
    if (!panel.hidden) show(id);
  };
  refreshAgents();
  on('ai:screen', ({ id, tabId }) => {
    const t = tabById(tabId);
    api.AIScreen(id, t?.term ? screenText(t) : '').catch(() => {});
  });
  aiHooks.closed = id => {
    chats.delete(id);
    if (focusId === id) focusId = null;
    if (shownId === id) show(null);
  };
  aiHooks.key = () => {
    if (panel.hidden) { setOpen(true); focusPanel(); } else if (!panel.contains(document.activeElement)) focusPanel(); else setOpen(false);
  };
  addActivity({ id: 'btn-ai', label: `AI (${KEY.ai})`, order: 45, action: () => (panel.hidden ? aiHooks.key() : setOpen(false)),
    icon: '<path d="M12 3l1.6 4.4L18 9l-4.4 1.6L12 15l-1.6-4.4L6 9l4.4-1.6z"/><path d="M18.5 14.5l.8 2.2 2.2.8-2.2.8-.8 2.2-.8-2.2-2.2-.8 2.2-.8z"/>' });
  on('aichat', event);
  setMode('chat');
}

// paintSeg draws the header's tabs: Chat, each agent running here (with
// a dot while it runs and × to stop it), and + to start one.
function paintSeg() {
  const tab = (m, label, title, cls = '') => {
    const b = h('button', { type: 'button', role: 'tab', class: cls, dataset: { mode: m }, title, text: label, 'aria-selected': String(mode === m), on: { click: () => setMode(m) } });
    b.classList.toggle('on', mode === m);
    return b;
  };
  const items = [tab('chat', 'Chat', 'A chat with a model through your API key')];
  for (const r of runs.values()) {
    const m = `run:${r.agent}`;
    items.push(h('span', { class: `ai-run${mode === m ? ' on' : ''}` },
      tab(m, r.name, r.ended ? `${r.name} ended` : `${r.name}${r.model ? ` (${r.model})` : ''} is running`, r.ended ? 'ended' : 'running'),
      h('button', { type: 'button', class: 'ai-x', title: r.ended ? `Close ${r.name}` : `Stop ${r.name}`, 'aria-label': r.ended ? `Close ${r.name}` : `Stop ${r.name}`, text: '×', on: { click: () => stopAgent(r) } })));
  }
  items.push(tab('agent', runs.size ? '+' : '+ Agent', 'Start an agent (Claude Code, Codex …) here, working on the session', 'ai-add'));
  seg.replaceChildren(...items);
}

// setMode switches the panel between the chat, the list of agents and an
// agent running here.
function setMode(m) {
  if (m.startsWith('run:') && !runs.has(m.slice(4))) m = 'agent';
  mode = m;
  paintSeg();
  const r = currentRun();
  log.hidden = foot.hidden = m !== 'chat';
  agentFoot.hidden = m === 'chat';
  agentBox.hidden = m !== 'agent';
  agentArea.hidden = !r;
  for (const x of runs.values()) x.host.hidden = x !== r;
  newBtn.hidden = m !== 'chat';
  panel.setAttribute('aria-label', m === 'chat' ? 'AI chat' : r ? `AI agent ${r.name}` : 'AI agents');
  if (r) { renderRunning(); requestAnimationFrame(() => r.tab?.fitAndResize()); }
  else if (m === 'agent') refreshAgents().then(() => { if (mode === 'agent') renderAgents(); });
  if (!panel.hidden) focusPanel();
}

// focusPanel puts the keys where the panel works: the message field, or
// the agent shown.
function focusPanel() {
  if (mode === 'chat') { input.focus(); return; }
  const r = currentRun();
  if (r?.tab && !r.ended) requestAnimationFrame(() => r.tab?.focus());
}

function setOpen(open) {
  panel.hidden = !open;
  document.getElementById('btn-ai')?.classList.toggle('on', open);
  document.getElementById('app').style.setProperty('--ai-col', open ? `${width}px` : '0px');
  if (open) { refreshInfo(); show(activeTerminal()?.id || null); requestAnimationFrame(() => currentRun()?.tab?.fitAndResize()); } else activeTerminal()?.focus();
}

async function refreshInfo() {
  const was = info ? `${info.ready} ${info.vaultLocked}` : '';
  info = await api.AIChatInfo().catch(() => null);
  paintFoot();
  // Only when it changed: a click in the panel must not lose its button.
  if (info && `${info.ready} ${info.vaultLocked}` !== was && shownId && !chatFor(shownId).items.length) renderLog();
}

function paintFoot() {
  const m = /** @type {HTMLButtonElement} */ (foot.querySelector('.ai-model'));
  const ch = shownId ? choice(chatFor(shownId)) : info?.ready ? choice({ provider: '', model: '' }) : null;
  m.textContent = ch ? `${providerName(ch.p)} · ${ch.model} ▾` : '';
  m.hidden = !ch;
  const busy = !!(shownId && chatFor(shownId).busy);
  sendBtn.textContent = busy ? 'Stop' : 'Send';
  sendBtn.classList.toggle('primary', !busy);
  sendBtn.disabled = !shownId;
  input.disabled = !shownId;
  dataLine.textContent = ch ? whereTo(ch.p) : '';
}

// local: the provider's server is on this computer (nothing leaves it).
function local(p) {
  if (p.kind !== 'compatible' || !p.url) return false;
  try { return /^(localhost|127\.\d+\.\d+\.\d+|\[::1\])$/i.test(new URL(p.url).hostname); } catch { return false; }
}

function whereTo(p) {
  return local(p) ? 'Stays on this computer.' : `Goes to ${providerName(p)} through your API key. Passwords and keys YACM knows are masked.`;
}

// acknowledge asks once, before the first use of an AI service, whether
// what the session shows may go there (Settings > AI > Ask again resets it).
async function acknowledge(key, service, extra) {
  if ((state.settings.aiAcknowledged || []).includes(key)) return true;
  const ok = await confirmDialog({
    title: `Send session output to ${service}?`,
    message: h('div', {},
      h('p', { text: `What you ask and what the session shows goes to ${service}${extra ? ` ${extra}` : ''}. YACM masks the passwords and keys it knows, but configurations and output can hold other things your company keeps private: addresses, names, customers.` }),
      h('p', { text: 'Follow your company\'s rules on AI services. A local model (Ollama, LM Studio) keeps everything on this computer. YACM asks this once for each service.' })),
    ok: 'Continue',
  });
  if (!ok) return false;
  await saveSettings({ aiAcknowledged: [...(state.settings.aiAcknowledged || []), key] }).catch(() => {});
  return true;
}

export async function refreshAgents() {
  agents = await api.AIAgents().catch(() => []) || [];
}

// renderAgents fills the Agent side: the agents with where they are, the
// chosen one's model, and Start.
function renderAgents() {
  const list = agents.length ? agents : [];
  if (!agentPick || !list.some(g => g.id === agentPick)) agentPick = (list.find(g => g.path) || list[0])?.id || '';
  const rows = list.map(g => h('label', { class: `ai-agent-row${g.id === agentPick ? ' on' : ''}${g.path ? '' : ' missing'}` },
    h('input', { type: 'radio', name: 'ai-agent', checked: g.id === agentPick, on: { change: () => { agentPick = g.id; renderAgents(); } } }),
    h('span', { class: 'ai-agent-name', text: g.name }),
    runs.has(g.id) ? h('span', { class: 'pill ok', text: runs.get(g.id)?.ended ? 'ended' : 'running' })
    : g.path ? h('span', { class: 'pill ok', text: 'installed' }) : h('a', { href: '#', class: 'ai-agent-get', text: 'Get it', title: g.install, on: { click: e => { e.preventDefault(); runtime.openURL(g.install); } } })));
  agentBox.replaceChildren(
    h('p', { class: 'ai-empty', text: 'An agent is a program for the command line, signed in with your own subscription. It runs here in the panel and works on the session you look at through YACM\'s AI connector: show commands where the group allows them, anything else after you approve it.' }),
    h('div', { class: 'ai-agent-list', role: 'radiogroup', 'aria-label': 'Agent' }, ...rows),
    list.some(g => !g.path) ? h('p', { class: 'ai-empty', text: 'Not found? Install it (Get it), or set where it is in Settings > AI > AI agents.' }) : null);
  const g = list.find(x => x.id === agentPick);
  const models = state.settings.aiAgentModels || {};
  const model = /** @type {HTMLInputElement} */ (h('input', { type: 'text', class: 'ai-agent-model', spellcheck: false, value: models[agentPick] || '', disabled: !g?.canModel,
    placeholder: g?.canModel ? 'Model (empty: the agent\'s default)' : `${g?.name || 'The agent'} chooses its model itself`, 'aria-label': 'Model', list: 'ai-agent-models' }));
  const opts = h('datalist', { id: 'ai-agent-models' }, ...(g?.models || []).map(m => h('option', { value: m })));
  const here = g ? runs.get(g.id) : undefined;
  if (here) model.disabled = true;
  const start = h('button', { class: 'btn small primary', text: here ? 'Show' : 'Start', disabled: !g?.path && !here,
    title: here ? `${g?.name} runs here already; one of each agent at a time` : '',
    on: { click: () => { if (here) setMode(`run:${here.agent}`); else if (g) startAgent(g.id, shownId || '', model.value.trim()); } } });
  model.addEventListener('keydown', e => { if (e.key === 'Enter') { e.preventDefault(); start.click(); } });
  agentFoot.replaceChildren(
    h('div', { class: 'ai-foot-row' }, h('span', { class: 'ai-agent-pick', text: g ? g.name : 'No agent' }), model, opts, start),
    h('div', { class: 'ai-data', text: g ? `${g.name} sends its work to ${g.company} under your own sign-in. Passwords YACM knows never reach it.` : '' }));
}

// startAgent checks the agent and the session, turns on the AI connector
// if the user agrees, and runs the agent in the panel.
async function startAgent(agent, besideId, model = '') {
  let chk;
  try {
    chk = await api.AIAgentCheck(agent, besideId);
  } catch (e) {
    toast(errMsg(e), 'error', 10000);
    return;
  }
  const g = agents.find(x => x.id === agent);
  if (!(await acknowledge(`agent:${agent}`, g?.company || chk.name, `(${chk.name}, under your own sign-in)`))) return;
  if (!chk.connector) {
    const ok = await confirmDialog({
      title: `Start ${chk.name}?`,
      message: 'AI agents work on your sessions through YACM\'s AI connector (Settings > AI > AI connector), which is off. It listens only on this computer. Turn it on?',
      ok: 'Turn on and start',
    });
    if (!ok) return;
    try { await saveSettings({ aiConnector: true }); } catch (e) { toast(errMsg(e), 'error'); return; }
  }
  if (chk.session && chk.access === 'none') {
    toast(`${chk.session} gives AI assistants no access, so ${chk.name} cannot work in it: AI assistants may run, in Edit > Connection or Edit group and defaults.`, 'info', 10000);
  } else if (chk.session && !chk.access) {
    toast(`${chk.name} works on saved terminal sessions (SSH, telnet, serial, IPMI, local); ${chk.session} is not one.`, 'info', 8000);
  }
  if ((state.settings.aiAgentModels || {})[agent] !== model) {
    const models = { ...(state.settings.aiAgentModels || {}) };
    if (model) models[agent] = model; else delete models[agent];
    saveSettings({ aiAgentModels: models }).catch(() => {});
  }
  await runHere(agent, chk.name, model, g?.company || '');
}

// runHere starts the agent in a terminal of its own in the panel, or shows
// it when it runs here already (one of each kind).
async function runHere(agent, name, model, company) {
  const old = runs.get(agent);
  if (old && !old.ended) { setMode(`run:${agent}`); return; }
  if (old) removeRun(old);
  const host = h('div', { class: 'ai-agent-term', hidden: true });
  agentArea.append(host);
  /** @type {AgentRun} */
  const r = { tab: null, agent, name, model, company, ended: '', host };
  new ResizeObserver(() => { if (!host.hidden) r.tab?.fitAndResize(); }).observe(host);
  runs.set(agent, r);
  setMode(`run:${agent}`);
  try {
    const t = await startHostedAgent(agent, name, model, host, { ended: msg => { if (runs.get(agent) === r) agentEnded(r, msg); } });
    if (runs.get(agent) !== r) { stopHosted(t.id); return; } // stopped while it started
    r.tab = t;
    if (currentRun() === r) { renderRunning(); focusPanel(); }
  } catch (e) {
    if (runs.get(agent) !== r) return;
    removeRun(r);
    setMode('agent');
    toast(errMsg(e), 'error', 9000);
  }
}

function removeRun(r) {
  if (runs.get(r.agent) === r) runs.delete(r.agent);
  r.host.remove();
}

// afterRun is what the panel shows once an agent left it: another agent
// still here (the last started), else the list.
const afterRun = () => ([...runs.values()].at(-1) ? `run:${[...runs.values()].at(-1)?.agent}` : 'agent');

function agentEnded(r, msg) {
  r.ended = msg ? `${msg[0].toUpperCase()}${msg.slice(1)}` : 'It ended';
  paintSeg();
  if (currentRun() === r) renderRunning();
}

// renderRunning is the bar under the agent shown.
function renderRunning() {
  const r = currentRun();
  if (!r) return;
  const btn = (text, title, click, disabled = false) => h('button', { class: 'btn small', text, title, disabled, on: { click } });
  agentFoot.replaceChildren(
    h('div', { class: 'ai-foot-row' },
      h('span', { class: 'ai-agent-pick ai-grow', text: r.ended ? `${r.name} ended` : `${r.name}${r.model ? ` · ${r.model}` : ''}` }),
      btn('Open as tab', 'Move the agent into a tab of its own beside the session, for more room', () => agentToTab(r), !r.tab || !!r.ended),
      btn('Restart', `Start ${r.name} again`, () => restartAgent(r)),
      btn(r.ended ? 'Close' : 'Stop', r.ended ? `Close ${r.name}` : `End ${r.name}`, () => stopAgent(r))),
    h('div', { class: 'ai-data', text: r.ended ? `${r.ended}.` : `${r.name} works on the session you look at, through YACM's AI connector, and sends its work to ${r.company || 'its company'} under your own sign-in.${runs.size > 1 ? ' Agents on the same session take turns with their commands.' : ''}` }));
}

async function stopAgent(r) {
  if (!r.ended && !(await confirmDialog({ title: `Stop ${r.name}?`, message: `${r.name} ends, and its conversation with it.`, ok: 'Stop' }))) return;
  if (r.tab) stopHosted(r.tab.id);
  removeRun(r);
  setMode(mode === `run:${r.agent}` ? afterRun() : mode);
}

async function restartAgent(r) {
  if (!r.ended && !(await confirmDialog({ title: `Restart ${r.name}?`, message: `${r.name} starts again; its conversation so far ends.`, ok: 'Restart' }))) return;
  if (r.tab) stopHosted(r.tab.id);
  removeRun(r);
  await startAgent(r.agent, shownId || '', r.model);
}

// agentToTab moves a running agent into a tab beside the session. The
// panel closes when no other agent runs in it.
function agentToTab(r) {
  if (!r.tab || r.ended) return;
  runs.delete(r.agent);
  tabFromHosted(r.tab.id, shownId || '');
  r.host.remove();
  setMode(afterRun());
  if (!runs.size) setOpen(false);
}

// modelMenu lists the models of every provider set up; the choice holds
// for this tab's chat (from its next question on) and for new chats.
function modelMenu(btn) {
  if (!shownId) return;
  const c = chatFor(shownId);
  const cur = choice(c);
  const items = [];
  for (const p of info?.providers || []) {
    if (items.length) items.push('-');
    if (!usable(p)) {
      items.push({ label: `${providerName(p)}: ${(p.models || []).length ? 'no API key' : 'no models'}`, disabled: true });
      continue;
    }
    for (const m of p.models) {
      const on = cur?.p.id === p.id && cur?.model === m;
      items.push({ label: `${on ? '✓ ' : ''}${m}`, key: providerName(p), action: () => pick(c, p, m) });
    }
  }
  items.push('-', { label: 'Providers and models…', action: setup });
  const r = btn.getBoundingClientRect();
  const menu = contextMenu(r.left, r.top, items);
  menu.style.top = `${Math.max(4, r.top - menu.getBoundingClientRect().height - 4)}px`;
}

function pick(c, p, model) {
  const cur = choice(c);
  if (cur?.p.id === p.id && cur.model === model) return;
  c.provider = p.id;
  c.model = model;
  if (c.items.length) add(shownId, c, { role: 'note', text: `Now with ${providerName(p)} · ${model}.` });
  if (info) { info.provider = p.id; info.model = model; }
  saveSettings({ aiChatProvider: p.id, aiChatModel: model }).catch(() => {});
  paintFoot();
  input.focus();
}

// show puts the conversation of a tab in the panel (null: no terminal tab).
function show(id) {
  let t = id ? tabById(id) : null;
  if (isAgent(t)) { // an agent's tab: the chat of the session beside it
    id = focusId;
    t = id ? tabById(id) : null;
  }
  if (t && t.kind !== 'terminal') id = null;
  if (shownId && shownId !== id && chats.has(shownId)) chatFor(shownId).draft = input.value;
  const changed = shownId !== id;
  shownId = id;
  sub.textContent = id ? tabName(t) : '';
  if (changed) input.value = id ? chatFor(id).draft : '';
  renderLog();
  paintFoot();
  if (mode === 'agent') renderAgents(); else if (currentRun()) renderRunning();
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
      h('p', { text: 'The chat uses your own API keys for Anthropic (Claude), OpenAI, or servers with the OpenAI API (GitHub Models, Azure OpenAI, OpenRouter, Ollama, LM Studio …), as many as you have; you switch between their models here. The keys are kept in the vault.' }),
      info.vaultLocked ? h('p', { class: 'hint', text: 'Unlock the vault first: the API key is kept in it.' }) : null,
      h('button', { class: 'btn small primary', text: 'Set up', on: { click: setup } }));
  }
  return h('div', { class: 'ai-empty' },
    h('p', { text: 'Ask about what this session shows. The AI reads the tab and runs commands in it as far as the session or its group lets AI assistants (AI assistants may run): nothing, show commands only, or show commands at once and any other command after you click Run. Passwords never reach it; secrets in the output are masked.' }),
    h('div', { class: 'ai-examples' }, ...EXAMPLES.map(x => h('button', { class: 'ai-chip', text: x, on: { click: () => { input.value = x; input.focus(); } } }))));
}

function build(it) {
  it.dirty = false;
  switch (it.role) {
    case 'user': return h('div', { class: 'ai-msg user', text: it.text });
    case 'bot': return h('div', { class: 'ai-msg bot' }, ...md(it.text || ''), it.streaming ? null : replyTools(it));
    case 'error': return h('div', { class: 'ai-msg err', text: it.text });
    case 'note': return h('div', { class: 'ai-note', text: it.text });
    case 'tool': return tool(it);
  }
  return h('div');
}

// replyTools: Copy and Report under a finished reply. Report is in sight,
// not only in the right-click menu: the Microsoft Store asks apps with
// generative AI for a way to report a reply that users can find.
function replyTools(it) {
  return h('div', { class: 'ai-msg-tools' },
    h('button', { type: 'button', text: 'Copy', title: 'Copy this reply', on: { click: () => { if (it.el) runtime.copy(msgText(it.el)); toast('Copied.'); } } }),
    h('span', { 'aria-hidden': 'true', text: '·' }),
    h('button', { type: 'button', text: 'Report', title: 'Report a harmful or inappropriate reply to the YACM authors', on: { click: () => reportReply(it.el) } }));
}

// msgText is a message as it reads, without the tools under it.
function msgText(el) {
  let text = el.innerText;
  const tools = /** @type {HTMLElement | null} */ (el.querySelector('.ai-msg-tools'))?.innerText;
  if (tools && text.endsWith(tools)) text = text.slice(0, -tools.length);
  return text.trim();
}

// itemOf finds the chat item an element in the log shows.
function itemOf(el) {
  return [...chats.values()].flatMap(c => c.items).find(x => x.el === el);
}

// refused: a command "AI assistants may run" did not let the AI run, with
// the way to change that (the session's editor, where it is set).
function refused(it) {
  const cmds = it.commands || [];
  const n = it.nodeId ? state.byId.get(it.nodeId) : null;
  const why = it.access === 'read' ? 'In this session AI assistants may run show commands only.' : 'AI assistants may not run commands in this session.';
  const change = async () => {
    const { editSession } = await import('./editor.js');
    editSession(n, '', 'Connection');
    setTimeout(() => /** @type {HTMLElement | null} */ (document.querySelector('select[aria-label="AI assistants may run"]'))?.focus(), 150);
  };
  return h('div', { class: 'ai-refused' },
    h('div', { class: 'ai-tool' }, h('span', { class: 'ai-tool-dot skipped' }), h('span', { text: 'Not run ' }),
      h('code', { text: cmds.length > 1 ? `${cmds[0]} … (${cmds.length} commands)` : cmds[0] || '' })),
    h('div', { class: 'ai-refused-why' }, h('span', { text: n ? why : `${why} Save the session to change that.` }),
      n ? h('button', { type: 'button', class: 'btn small', text: it.access === 'read' ? 'Change what AI may run…' : 'Allow show commands…', on: { click: change } }) : null));
}

function tool(it) {
  const cmds = it.commands || [];
  if (it.name === 'read_output') {
    return h('div', { class: 'ai-tool' }, h('span', { class: 'ai-tool-dot done' }), h('span', { text: `Read the tab (${it.detail || 'output'})` }));
  }
  if (it.name === 'yacm_help') {
    return h('div', { class: 'ai-tool' }, h('span', { class: 'ai-tool-dot done' }), h('span', { text: 'Looked in the YACM guide' }));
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
  if (it.status === 'refused') return refused(it);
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
  // Anything but more text ends the reply being written: it gets its tools.
  const prev = c.items[c.items.length - 1];
  if (ev.kind !== 'text' && prev?.role === 'bot' && prev.streaming) {
    prev.streaming = false;
    later(ev.tabId, prev);
  }
  switch (ev.kind) {
    case 'text': {
      let last = c.items[c.items.length - 1];
      if (!last || last.role !== 'bot') { last = { role: 'bot', text: '', model: c.sentWith || '', streaming: true }; add(ev.tabId, c, last); }
      last.text += ev.text;
      later(ev.tabId, last);
      break;
    }
    case 'approve':
    case 'tool': {
      let it = c.items.find(x => x.callId === ev.callId);
      const fields = { name: ev.name || it?.name || 'run_command', commands: ev.commands || it?.commands, detail: ev.detail, status: ev.kind === 'approve' ? 'ask' : ev.status, access: ev.access, nodeId: ev.nodeId };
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
  const pick = choice(c);
  if (pick && !local(pick.p) && !(await acknowledge(pick.p.id, providerName(pick.p), 'through your API key'))) return;
  try {
    if (!c.opened) { await api.AIChatOpen(id, screenText(t)); c.opened = true; }
    c.busy = true;
    add(id, c, { role: 'user', text });
    input.value = c.draft = '';
    paintFoot();
    const ch = choice(c);
    c.sentWith = ch ? `${providerName(ch.p)} · ${ch.model}` : '';
    await api.AIChatSend(id, text, ch?.p.id || '', ch?.model || '');
  } catch (e) {
    c.busy = false;
    add(id, c, { role: 'error', text: errMsg(e) });
    paintFoot();
  }
}

// REPORT_TO takes reports of harmful or inappropriate AI replies (the
// Microsoft Store asks apps with generative AI for a way to report them).
// By email, not a public issue: a reply can quote what a device printed.
export const REPORT_TO = 'support@yacm.app';

// reportReply opens an email to the YACM authors with a chat reply, which
// the user can edit first. The reply was written by the user's own AI
// provider; YACM passes it on only when the user sends the email.
async function reportReply(el) {
  const it = itemOf(el);
  const reply = (it?.text || el.innerText || '').trim();
  const start = await api.GetStartInfo().catch(() => null);
  const text = h('textarea', { class: 'ai-report-text', rows: 10, spellcheck: false, 'aria-label': 'The report' });
  text.value = [
    'What is wrong with this reply:',
    '',
    '',
    `Model: ${it?.model || 'unknown'}`,
    `YACM: ${start?.version || ''}`,
    '',
    'The reply:',
    reply.length > 1500 ? `${reply.slice(0, 1500)}\n[…]` : reply,
  ].join('\n');
  // Mail programs take links of about 2000 characters; Copy has it all.
  const mail = () => {
    const link = b => `mailto:${REPORT_TO}?subject=${enc('YACM AI reply report')}&body=${enc(b)}`;
    let body = text.value;
    while (body && link(body).length > 1900) body = `${body.slice(0, Math.floor(body.length * 0.9)).trimEnd()}\n[…]`;
    return link(body);
  };
  openDialog({
    title: 'Report this reply',
    medium: true,
    initialFocus: text,
    body: h('div', {},
      h('p', { text: `Tell the YACM authors about a harmful or inappropriate AI reply. This opens an email to ${REPORT_TO} with the text below; nothing is sent until you send it. Remove anything from your devices you do not want to share.` }),
      text),
    buttons: [
      { label: 'Cancel' },
      { label: 'Copy', onClick: () => { runtime.copy(`${REPORT_TO}\n\n${text.value}`); toast(`Copied. Send it to ${REPORT_TO}.`); } },
      { label: 'Open email', kind: 'primary', default: true, onClick: () => { runtime.openURL(mail()); } },
    ],
  });
}

// enc encodes for a mailto link that Wails lets through: it refuses
// ! ' ( ) * ~ even inside a query.
const enc = s => encodeURIComponent(s).replace(/[!'()*~]/g, c => `%${c.charCodeAt(0).toString(16).toUpperCase()}`);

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
  openSettings(() => refreshInfo(), 'ai');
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
      h('button', { class: 'btn small', text: lines > 1 ? 'Send all' : 'Insert', title: lines > 1 ? 'Send the lines to the device, each after the prompt comes back' : 'Put it at the prompt; you press Enter',
        on: { click: e => insert(code, lines, /** @type {HTMLButtonElement} */ (e.currentTarget)) } })));
}

// insert puts one line at the prompt. Several lines go one at a time, each
// after the prompt came back (AIChatInsert): pasted at once, a pager would
// take the first letter of the next line.
async function insert(code, lines, btn) {
  const id = shownId;
  const t = tabById(id);
  if (!t || t.state !== 'connected') { toast('The session is not connected.', 'error'); return; }
  if (lines < 2) { t.paste(code.trim()); return; }
  const ok = await confirmDialog({
    title: `Send ${lines} lines to ${tabName(t)}?`,
    message: h('div', {},
      h('p', { text: 'One line at a time, each after the prompt comes back; pagers are answered. A question from the device stops it.' }),
      h('pre', { class: 'hostkey', style: { maxHeight: '220px', overflow: 'auto', whiteSpace: 'pre-wrap' }, text: code.replace(/\s+$/, '') })),
    ok: 'Send',
  });
  if (!ok) return;
  btn.disabled = true;
  btn.textContent = 'Sending…';
  try {
    const r = await api.AIChatInsert(id, code);
    const rest = r.left ? ` ${r.left} more ${r.left === 1 ? 'line was' : 'lines were'} not sent.` : '';
    if (r.question) toast(`The device asks “${r.question}”: answer it in the terminal.${rest}`, 'info', 8000);
    else if (r.timeout) toast(`No prompt came back after line ${r.sent}.${rest}`, 'error', 8000);
  } catch (e) {
    toast(errMsg(e), 'error');
  } finally {
    btn.disabled = false;
    btn.textContent = 'Send all';
    t.focus();
  }
}

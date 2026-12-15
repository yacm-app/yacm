// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

// A stand-in for the Go backend, so the user interface can be tested in a
// browser without Wails. It keeps sessions in memory and records every call
// in window.__calls; tests send backend events with window.__emit(name, data).
// Loaded with page.addInitScript before the page's own scripts.
(() => {
  const cfg = window.__mockConfig || {};
  const listeners = {};
  const calls = [];
  window.__calls = calls;
  window.__emit = (name, data) => (listeners[name] || []).forEach(cb => cb(data));

  const settings = Object.assign({
    fontFamily: '', fontSize: 14, scrollback: 10000, theme: 'dark', copyOnSelect: false, rightClick: 'menu',
    hostnameRename: 'ask', useSystemKnownHosts: false, defaultLogDir: '', autoLockMinutes: 0, sidebarWidth: 320,
    pasteDelay: 0, highlight: true, highlightRules: [], snippets: [], teamLibraries: [],
    lastSeenVersion: '0.6.0', reopenSessions: false, updateCheck: 'off',
  }, cfg.settings || {});
  let nodes = cfg.nodes || [
    { id: 'g1', parentId: '', name: 'DC Zagreb', isGroup: true, expanded: true, order: 0 },
    { id: 's1', parentId: 'g1', name: 'core-sw1', order: 0, session: { protocol: 'ssh', host: '10.0.0.1', port: 22, user: 'admin' } },
    { id: 's2', parentId: 'g1', name: 'core-sw2', order: 1, session: { protocol: 'ssh', host: '10.0.0.2', port: 22, user: 'admin' } },
    { id: 's3', parentId: '', name: 'old-router', order: 1, session: { protocol: 'telnet', host: '10.9.9.9', port: 23 } },
  ];
  const backups = cfg.backups || [];
  let favorites = cfg.favorites || [];
  let uploads = 0;
  const servers = {};
  const localSorts = cfg.localSorts || {};
  const pm = { keepass: false, bitwarden: false };
  const vault = { locked: !!cfg.vaultLocked, quick: !!cfg.quickEnabled };
  let lowPortAllowed = 1024;
  const clusters = () => {
    const c = {};
    for (const n of nodes) for (const name of n.session?.clusters || []) c[name] = (c[name] || 0) + 1;
    return c;
  };
  const aiKeys = { ...(cfg.aiKeys || {}) };
  const claudeDesktop = { found: true, files: ['C:\\Users\\ivan\\AppData\\Roaming\\Claude\\claude_desktop_config.json'], added: false, other: false, error: '', ...(cfg.claudeDesktop || {}) };
  const impl = {
    GetState: () => ({ nodes: structuredClone(nodes), settings: structuredClone(settings), clusters: clusters(), credentials: [], teamSnippets: cfg.teamSnippets || [], teamLibraries: [] }),
    GetVaultStatus: () => ({ exists: true, unlocked: !vault.locked, secrets: 0, dataDir: '/data' }),
    UnlockVault: pw => { if (pw === 'wrong') throw new Error('wrong master password or damaged vault'); vault.locked = false; },
    LockVault: () => { vault.locked = true; },
    QuickUnlockStatus: () => (cfg.quick ? { supported: true, name: 'Windows Hello', available: true, reason: '', enabled: vault.quick, interrupted: cfg.quick === 'interrupted' } : { supported: false }),
    EnableQuickUnlock: () => { vault.quick = true; },
    DisableQuickUnlock: () => { vault.quick = false; },
    QuickUnlockVault: () => { if (cfg.quick === 'cancel') throw new Error('canceled: enter the master password, or try again'); vault.locked = false; },
    DataFolderStatus: () => ({ path: '/data', source: 'default', readOnly: false, unavailable: false }),
    About: () => ({ app: cfg.version || '0.6.0', dataDir: '/data', go: 'go1.27', wails: 'v2.12.0', xcrypto: 'v0.58.0' }),
    GetStartInfo: () => ({ version: cfg.version || '0.6.0', lastSeen: settings.lastSeenVersion, fresh: !!cfg.fresh, demoFile: cfg.demoFile || '' }),
    MarkVersionSeen: () => { settings.lastSeenVersion = cfg.version || '0.6.0'; return null; },
    GetOpenTabs: () => cfg.openTabs || { sessions: [], active: -1 },
    SaveOpenTabs: () => null,
    RecentSessions: () => cfg.recent || [],
    Favorites: () => favorites.slice(),
    SetFavorite: (id, on) => { favorites = favorites.filter(x => x !== id); if (on) favorites.push(id); return favorites.slice(); },
    LogNamePreview: t => (t || '{group}/{name}_{date}_{time}.log').replace('{group}', 'Zagreb').replace('{name}', 'core-sw1').replace('{date}', '2026-10-28').replace('{time}', '13-35-01').replace('{ticket}', 'CHG0012345'),
    TakeTeamChanges: () => cfg.teamChanges || [],
    TeamLibraries: () => [],
    ImportSources: () => [],
    ImportSourceCounts: () => cfg.sourceCounts || [],
    PreviewForeign: (kind, path) => ({ kind, name: path, path, foreign: cfg.foreign || { label: 'SecureCRT', sessions: 3, groups: 1, secrets: 2, automated: 1, profiles: 2, jumps: 1 } }),
    InspectImport: path => cfg.yacmInfo ? { kind: 'yacm', name: 'backup.yacm', path, info: cfg.yacmInfo } : ({ kind: 'securecrt', name: path, path, foreign: cfg.foreign || { label: 'SecureCRT', sessions: 3, groups: 1, secrets: 2, automated: 1, profiles: 2, jumps: 1 } }),
    ImportForeign: req => ({ source: 'SecureCRT', sessions: req.parts?.sessions === false ? 0 : 3, profiles: req.parts?.profiles === false ? 0 : 2, secrets: 0, automated: 0, skipped: [], warnings: [] }),
    ListBackups: () => backups,
    KnownHostEntries: () => [],
    NetBoxDefaults: () => ({ url: '', hasToken: false }),
    AIConnectorInfo: () => ({ command: '/opt/yacm/yacm', args: ['mcp'], running: !!settings.aiConnector, audit: '/data/mcp-audit.log' }),
    ClaudeDesktopStatus: () => ({ ...claudeDesktop }),
    AIChatInfo: () => {
      const ps = settings.aiProviders || [];
      const ok = p => (aiKeys[p.id] || p.kind === 'compatible') && (p.models || []).length;
      const def = ps.find(p => p.id === settings.aiChatProvider && ok(p) && settings.aiChatModel) || null;
      const first = def || ps.find(ok);
      return { providers: structuredClone(ps), keys: { ...aiKeys }, vaultLocked: false, ready: !!first,
        provider: first?.id || '', model: def ? settings.aiChatModel : first?.models[0] || '' };
    },
    AIChatSaveKey: (id, key) => { aiKeys[id] = !!key; },
    AIAgents: () => [
      { id: 'claude', name: 'Claude Code', path: '/usr/local/bin/claude', custom: '', install: 'https://code.claude.com/docs/en/setup', company: 'Anthropic', models: ['opus', 'sonnet', 'haiku'], canModel: true },
      { id: 'codex', name: 'Codex', path: '', custom: '', install: 'https://developers.openai.com/codex/cli', company: 'OpenAI', models: [], canModel: true },
      { id: 'gemini', name: 'Gemini CLI', path: '/usr/local/bin/gemini', custom: '', install: 'https://github.com/google-gemini/gemini-cli', company: 'Google', models: [], canModel: true },
    ],
    AIAgentCheck: id => {
      if (id === 'codex') throw new Error('Codex is not installed (https://developers.openai.com/codex/cli), or set where it is in Settings > AI > AI agents');
      return { name: id === 'gemini' ? 'Gemini CLI' : 'Claude Code', connector: !!settings.aiConnector, access: 'read', session: 'core-sw1' };
    },
    AIChatModels: () => cfg.aiModels || ['claude-alpha', 'claude-beta'],
    AIChatInsert: (id, text) => cfg.aiInsert || { sent: text.split('\n').filter(l => l.trim()).length, left: 0, question: '', timeout: false },
    AddToClaudeDesktop: () => Object.assign(claudeDesktop, { added: true, other: false }),
    RemoveFromClaudeDesktop: () => Object.assign(claudeDesktop, { added: false, other: false }),
    NetBoxSyncInfo: id => { const g = nodes.find(n => n.id === id); return { groupName: g.name, link: g.netbox || null, sessions: nodes.filter(n => n.parentId === id && n.session).length, hasToken: true }; },
    NetBoxSyncPreview: () => cfg.syncPlan,
    NetBoxSync: req => { const g = nodes.find(n => n.id === req.groupId); g.netbox = { ...(g.netbox || {}), url: req.url, synced: '2026-12-03T10:00:00Z' }; return cfg.syncPlan; },
    DefaultHighlightRules: () => [],
    SessionsUnder: ids => {
      const out = new Set();
      const add = id => { const n = nodes.find(x => x.id === id); if (!n) return; if (n.isGroup) nodes.filter(c => c.parentId === id).forEach(c => add(c.id)); else out.add(id); };
      ids.forEach(add);
      return [...out];
    },
    SaveSettings: s => { Object.assign(settings, s); return null; },
    MoveNode: (id, parentId, index) => { const n = nodes.find(x => x.id === id); if (n) { n.parentId = parentId; n.order = index < 0 ? 9999 : index; } return null; },
    CopyNodes: (ids, parentId) => {
      let k = 0;
      const tops = [];
      const copy = (id, parent, top) => {
        const n = nodes.find(x => x.id === id);
        if (!n) return;
        const c = { ...structuredClone(n), id: `c${nodes.length + ++k}`, parentId: parent, order: 9999 };
        if (top && nodes.some(x => x.parentId === parent && x.name === c.name)) c.name += ' (copy)';
        nodes.push(c);
        if (top) tops.push(c.id);
        nodes.filter(x => x.parentId === id && x.id !== c.id).forEach(x => copy(x.id, c.id, false));
      };
      ids.forEach(id => copy(id, parentId, true));
      return tops;
    },
    PasswordManagerStatus: () => ({ keepassFile: settings.keepassFile || '', keepassUnlocked: pm.keepass, bitwardenUnlocked: pm.bitwarden }),
    UnlockKeePass: pw => { if (pw !== 'kp-master') throw new Error('the KeePass database could not be opened (wrong master password or key file?)'); pm.keepass = true; return null; },
    UnlockBitwarden: () => { pm.bitwarden = true; return null; },
    LockPasswordManagers: () => { pm.keepass = pm.bitwarden = false; return null; },
    CheckSecretSource: src => { if (src.ref !== 'Network/tacacs') throw new Error(`no KeePass entry "${src.ref}"`); return 'jsmith'; },
    LocalFolderSorts: () => localSorts,
    SetFolderSort: (id, sort) => {
      const n = nodes.find(x => x.id === id);
      if (!id || n?.library) { if (sort) localSorts[id] = sort; else delete localSorts[id]; } else if (n) { if (sort) n.sortBy = sort; else delete n.sortBy; }
      return null;
    },
    SetChildOrder: (parentId, ids) => { ids.forEach((id, i) => { const n = nodes.find(x => x.id === id); if (n && (n.parentId || '') === parentId) n.order = i; }); return null; },
    SetExpanded: (id, open) => { const n = nodes.find(x => x.id === id); if (n) n.expanded = open; return null; },
    DeleteNode: id => { nodes = nodes.filter(n => n.id !== id && n.parentId !== id); return null; },
    BulkUpdate: req => req.ids.length,
    PatchSessions: req => ({ changed: req.ids.length, skipped: [] }),
    SaveNode: n => {
      const copy = structuredClone(n);
      if (!copy.id) copy.id = `n${nodes.length + 1}`;
      nodes = nodes.filter(x => x.id !== copy.id).concat(copy);
      return copy;
    },
    LogUIError: msg => { (window.__uiErrors ||= []).push(msg); return null; },
    AnswerPrompt: () => null,
    RestoreBackup: () => null,
    // File transfer: a device with flash: and this computer's Downloads.
    FilesOpen: req => cfg.files ? { id: 'f1', name: 'core-sw1', kind: cfg.files.kind, home: cfg.files.home, roots: [], summary: 'curve25519-sha256 · ssh-ed25519 · aes128-gcm', shared: !!req.tabId } : ({ id: 'f1', name: 'core-sw1', kind: 'scp', home: 'flash:', roots: [{ path: 'flash:', size: 7897796608, free: 6000000000 }, { path: 'usb0:', size: 8e9, free: 7e9 }], summary: 'curve25519-sha256 · ssh-ed25519 · aes128-gcm', shared: !!req.tabId }),
    FilesClose: () => null,
    FilesList: (id, dir) => (cfg.files ? (dir === cfg.files.home ? cfg.files.list : []) : dir === 'flash:' ? [
      { name: 'tracelogs', path: 'flash:tracelogs', size: 4096, dir: true, mod: '2026-10-20T09:12:33Z' },
      { name: 'c8000v-universalk9.17.12.04.SPA.bin', path: 'flash:c8000v-universalk9.17.12.04.SPA.bin', size: 3145728, dir: false, mod: '2026-10-20T09:12:33Z' },
      { name: 'vlan.dat', path: 'flash:vlan.dat', size: 3384, dir: false, mod: '2026-10-20T09:12:33Z' },
    ] : []),
    FilesFree: () => 6000000000,
    FilesUpload: () => (uploads++ ? `x-up${uploads}` : 'x-up'),
    FilesUploadFolder: () => 'x-upd',
    FilesDownloadFolder: () => 'x-downd',
    FilesResume: () => 'x-resumed',
    FilesDiscard: () => null,
    ImportSessions: () => ({ groups: 0, sessions: 1, replaced: 0, profiles: 0, skippedExisting: 0, secrets: 0, knownHosts: 0, settingsApplied: true, skipped: [], warnings: [] }),
    FilesTempDir: () => '/tmp/yacm-0123456789ab',
    FilesDownload: () => 'x-down',
    LocalHome: () => '/home/ivan/Downloads',
    FileServerFolder: () => '/home/ivan/Downloads/YACM file servers',
    LocalRoots: () => [{ path: '/home/ivan', size: -1, free: -1 }, { path: '/', size: -1, free: -1 }],
    LocalList: dir => (dir === '/home/ivan/Downloads' ? cfg.local || [{ name: 'new-image.bin', path: '/home/ivan/Downloads/new-image.bin', size: 2048000, dir: false, mod: '2026-10-28T10:00:00Z' }] : []),
    LocalParent: p => p.replace(/\/[^/]*$/, '') || '/',
    LocalJoin: (d, n) => `${d}/${n}`,
    LocalExists: () => false,
    ChooseFiles: () => cfg.chooseFiles || [],
    ChooseFile: () => cfg.chooseFile || '',
    FileServerStatuses: () => ['tftp', 'http', 'scp', 'ftp'].map(k => servers[k] || { kind: k, running: false }),
    LocalAddresses: () => [{ ip: '10.1.1.5', interface: 'eth0' }],
    ChooseSaveAs: (title, dir, name) => `/home/ivan/Desktop/${name}`,
    SessionCommandToFile: () => 'x-cmd',
    ChooseSaveFile: (title, name) => `/home/user/${name}`,
    ExportSessions: path => ({ path, sessions: 2, groups: 1, secrets: 0, knownHosts: 0, settings: false }),
    SessionAddresses: ids => ids.map(id => nodes.find(n => n.id === id)).filter(n => n?.session).map(n => (n.session.protocol === 'ssh' && n.session.user ? `${n.session.user}@${n.session.host}` : n.session.host)),
    TunnelStatuses: () => cfg.tunnels || [],
    TunnelStop: () => null,
    SendBreak: () => null,
    FileServerAllowPort: port => { lowPortAllowed = port; return null; },
    CheckForUpdate: () => cfg.update || { current: '0.9.0-rc.1', newer: false, latest: '0.9.0-rc.1' },
    FileServerViaTunnel: (tabId, kind) => ({ address: '127.0.0.1', port: servers[kind]?.port || 0, via: 'core-sw1', reachable: true }),
    FileServerStart: cfg => (cfg.port < 1024 && window.__mockConfig?.lowPorts && lowPortAllowed > cfg.port
      ? (() => { throw new Error(`port ${cfg.port} needs administrator rights on this system: allow it once (YACM asks for the password), or choose a port above 1024 (for example 6969) and give it in the device command`); })()
      : servers[cfg.kind] = { kind: cfg.kind, running: true, port: cfg.port, bind: '', folder: cfg.folder, allowUpload: cfg.allowUpload, user: cfg.kind === 'scp' || cfg.kind === 'ftp' ? 'yacm' : '', password: cfg.kind === 'scp' || cfg.kind === 'ftp' ? 'Secret123abcd' : '', hostKey: 'SHA256:x', passivePorts: cfg.passivePorts || '' }),
  };
  const App = new Proxy({}, {
    get: (_, method) => (...args) => {
      calls.push({ method, args: structuredClone(args) });
      const fn = impl[method];
      try {
        return Promise.resolve(fn ? fn(...args) : null);
      } catch (e) {
        return Promise.reject(e);
      }
    },
  });
  window.go = { core: { App } };
  window.runtime = {
    EventsOn: (name, cb) => { (listeners[name] ||= []).push(cb); return () => { listeners[name] = listeners[name].filter(x => x !== cb); }; },
    EventsOff: () => {},
    ClipboardSetText: t => { window.__clipboard = t; return Promise.resolve(true); },
    ClipboardGetText: () => Promise.resolve(window.__clipboard || ''),
    BrowserOpenURL: url => { (window.__opened ||= []).push(url); },
  };
})();

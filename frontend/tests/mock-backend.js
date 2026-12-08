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
  // Session logs: one of core-sw1 being written, one older, one not matched.
  const logLines = Array.from({ length: 50000 }, (_, i) => (i === 41000 ? 'core-sw1#show interfaces status err-disabled' : `line ${i + 1} %LINK-3-UPDOWN: Interface Gi1/0/${i % 48}, changed state to up`));
  let logs = [
    { id: 'L1', sessionId: 's1', session: 'DC Zagreb / core-sw1', exists: true, file: '/data/logs/DC Zagreb/core-sw1_2026-12-08_10-00-00.log', start: '2026-12-08T10:00:00Z', end: '0001-01-01T00:00:00Z', host: '10.0.0.1', protocol: 'ssh', user: 'admin', ticket: 'CHG42', computer: 'pc', size: 3200000, missing: false, live: true, byName: false, clear: false },
    { id: 'L2', sessionId: 's2', session: 'DC Zagreb / core-sw2', exists: true, file: '/data/logs/DC Zagreb/core-sw2_2026-12-01_09-00-00.log', start: '2026-12-01T09:00:00Z', end: '2026-12-01T09:42:00Z', host: '10.0.0.2', protocol: 'ssh', user: 'admin', ticket: '', computer: 'pc', size: 1200, missing: false, live: false, byName: false, clear: false },
    { id: 'L3', sessionId: '', session: '', exists: false, file: '/data/logs/edge-old_20250101-101010.log', start: '2025-01-01T10:10:10Z', end: '2025-01-01T10:20:10Z', host: '', protocol: '', user: '', ticket: '', computer: '', size: 900, missing: false, live: false, byName: true, clear: false },
  ];
  const impl = {
    SessionLogs: f => structuredClone(logs.filter(l => !f.sessionId || l.sessionId === f.sessionId).filter(l => !f.folderId || ['s1', 's2'].includes(l.sessionId))),
    SessionLogOpen: () => ({ lines: logLines.length, size: 3200000, live: true }),
    SessionLogLines: (id, from, n) => logLines.slice(from, from + n),
    SessionLogFind: (id, q) => logLines.flatMap((l, i) => (l.includes(q) ? [i] : [])),
    SessionLogSearch: q => (q === 'err-disabled' ? [{ id: 'L1', count: 1 }] : []),
    SessionLogMatch: (id, sid) => { const l = logs.find(x => x.id === id); Object.assign(l, { sessionId: sid, exists: true, session: nodes.find(n => n.id === sid).name }); },
    SessionLogForget: id => { logs = logs.filter(x => x.id !== id); },
    SessionLogText: () => 'line 1\nline 2\n',
    TabLog: () => cfg.tabLog || '',
    GetState: () => ({ nodes: structuredClone(nodes), settings: structuredClone(settings), clusters: clusters(), credentials: [], teamSnippets: cfg.teamSnippets || [], teamLibraries: [] }),
    GetVaultStatus: () => ({ exists: true, unlocked: !vault.locked, secrets: 0, dataDir: '/data' }),
    UnlockVault: pw => { if (pw === 'wrong') throw new Error('wrong master password or damaged vault'); vault.locked = false; },
    QuickUnlockStatus: () => (cfg.quick ? { supported: true, name: 'Windows Hello', available: true, reason: '', enabled: vault.quick } : { supported: false }),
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

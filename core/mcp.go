// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package core

// The AI connector: AI assistants (Claude Desktop, local models…) reach
// YACM through "yacm mcp", which passes their MCP messages to a local
// socket of the running YACM. An assistant works with one session at a
// time, in a tab you can see; it never sees passwords; what it may run
// depends on the group (none, show commands from a list, or other commands
// after you approve them); every action goes into mcp-audit.log.

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/yacm-app/yacm/internal/applog"
	"github.com/yacm-app/yacm/internal/expect"
	"github.com/yacm-app/yacm/internal/logmask"
	"github.com/yacm-app/yacm/internal/mcp"
	"github.com/yacm-app/yacm/internal/store"
)

const (
	mcpSocket = "mcp.sock"
	mcpToken  = "mcp.token"
	mcpAudit  = "mcp-audit.log"
)

// mcpServer is the listening side in the running YACM.
type mcpServer struct {
	ln    net.Listener
	token string
	dir   string
}

// mcpDir is where the socket and token live: the default data folder,
// which is on this computer even when the sessions are in a shared one.
func (a *App) mcpDir() string {
	if a.loc.Default != "" {
		return a.loc.Default
	}
	return a.dataDir
}

// applyMCP starts or stops the connector to match the settings.
func (a *App) applyMCP() {
	on := a.store.Settings().AIConnector
	a.mcpMu.Lock()
	defer a.mcpMu.Unlock()
	if on == (a.mcp != nil) {
		return
	}
	if !on {
		a.mcp.ln.Close()
		os.Remove(filepath.Join(a.mcp.dir, mcpSocket))
		a.mcp = nil
		applog.Infof("AI connector: off")
		return
	}
	dir := a.mcpDir()
	if dir == "" {
		return
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return
	}
	token := hex.EncodeToString(b)
	if err := os.WriteFile(filepath.Join(dir, mcpToken), []byte(token+"\n"), 0o600); err != nil {
		applog.Warnf("AI connector: %v", err)
		return
	}
	sock := filepath.Join(dir, mcpSocket)
	os.Remove(sock)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		applog.Warnf("AI connector: %v", err)
		return
	}
	_ = os.Chmod(sock, 0o600)
	a.mcp = &mcpServer{ln: ln, token: token, dir: dir}
	applog.Infof("AI connector: on (%s)", sock)
	go a.acceptMCP(a.mcp)
}

func (a *App) acceptMCP(s *mcpServer) {
	for {
		c, err := s.ln.Accept()
		if err != nil {
			return
		}
		go a.serveMCP(s, c)
	}
}

// mcpCall is one tool call from the bridge, and mcpResult its answer: one
// JSON object per line each way, after the token line.
type mcpCall struct {
	Client string          `json:"client"`
	Tool   string          `json:"tool"`
	Args   json.RawMessage `json:"args,omitempty"`
}

type mcpResult struct {
	Text    string `json:"text"`
	IsError bool   `json:"isError"`
}

func (a *App) serveMCP(s *mcpServer, c net.Conn) {
	defer c.Close()
	r := bufio.NewReader(c)
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	line, err := r.ReadString('\n')
	if err != nil || subtle.ConstantTimeCompare([]byte(strings.TrimSpace(line)), []byte(s.token)) != 1 {
		return
	}
	_ = c.SetReadDeadline(time.Time{})
	h := &mcpTools{a: a}
	defer h.unbind()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 8<<20)
	enc := json.NewEncoder(c)
	for sc.Scan() {
		var call mcpCall
		if json.Unmarshal(sc.Bytes(), &call) != nil {
			return
		}
		text, isErr := h.Call(ctx, mcp.Client{Name: call.Client}, call.Tool, call.Args)
		if enc.Encode(mcpResult{text, isErr}) != nil {
			return
		}
	}
}

const mcpInstructions = "YACM is a connection manager for network devices. For questions about YACM itself (how to set something up, why something does not work), call yacm_help, which searches YACM's own guide. When the user works in YACM beside you, current_session connects you to the session they look at. Otherwise use list_sessions to find a device and open_session to connect to it (YACM logs in; you never see passwords). Then run_command runs show commands and read_output shows what the device printed. You work with one session at a time. Commands that change something are refused or need the user's approval in YACM, depending on the session's group."

// mcpTools runs the tools for one connected assistant.
type mcpTools struct {
	a      *App
	mu     sync.Mutex
	tab    *tab
	tap    *aiTap
	access string
	client string
}

func schema(props string, required ...string) json.RawMessage {
	req := ""
	if len(required) > 0 {
		b, _ := json.Marshal(required)
		req = `,"required":` + string(b)
	}
	return json.RawMessage(`{"type":"object","properties":{` + props + `}` + req + `}`)
}

func (h *mcpTools) Tools() []mcp.Tool {
	return []mcp.Tool{
		{Name: "current_session", Title: "The session the user looks at",
			Description: "Connects to the session the user is looking at in YACM (the terminal tab beside an agent, or the active tab) and returns its name, host, access and what its screen shows. Use it first when the user asks about \"this\" device or session.",
			InputSchema: schema(``),
			Annotations: &mcp.Annotations{ReadOnly: true}},
		{Name: "list_sessions", Title: "List sessions",
			Description: "Lists the saved sessions the assistant may use: id, folder path, name, host, connection type and access (read: show commands only; approve: other commands after the user approves them).",
			InputSchema: schema(`"filter":{"type":"string","description":"Only sessions whose name, folder or host contains this text"}`),
			Annotations: &mcp.Annotations{ReadOnly: true}},
		{Name: "open_session", Title: "Open a session",
			Description: "Connects to a saved session in a YACM tab the user can see, and makes it the session the other tools work on. YACM logs in by itself. Returns what the device printed after login.",
			InputSchema: schema(`"session":{"type":"string","description":"Session id, or its name or folder path as list_sessions shows it"}`, "session"),
			Annotations: &mcp.Annotations{ReadOnly: true, OpenWorld: true}},
		{Name: "run_command", Title: "Run a command",
			Description: "Sends a command (or several, one per line) to the open session and returns the output, until the prompt comes back. Read-only sessions take show/display/get commands, ping and traceroute only; in approve sessions other commands wait for the user's approval in YACM. Paging is answered by itself; secrets in the output are masked.",
			InputSchema: schema(`"command":{"type":"string","description":"The command; several lines run one after the other"},"timeout_seconds":{"type":"integer","description":"How long to wait for each command (default 30, at most 300)"}`, "command"),
			Annotations: &mcp.Annotations{Destructive: true, OpenWorld: true}},
		{Name: "read_output", Title: "Read the output",
			Description: "Returns the last lines the open session printed (since it was opened by the assistant), secrets masked.",
			InputSchema: schema(`"lines":{"type":"integer","description":"How many lines (default 50, at most 1000)"}`),
			Annotations: &mcp.Annotations{ReadOnly: true}},
		{Name: "close_session", Title: "Leave the session",
			Description: "Stops working with the open session. The tab stays open in YACM for the user.",
			InputSchema: schema(``),
			Annotations: &mcp.Annotations{ReadOnly: true}},
		yacmHelpTool,
	}
}

func (h *mcpTools) Call(ctx context.Context, c mcp.Client, name string, args json.RawMessage) (string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.client = c.Name
	if h.client == "" {
		h.client = "AI assistant"
	}
	if name == "yacm_help" {
		// The guide is the same for everyone and touches no session.
		return yacmHelp(args)
	}
	if !h.a.store.Settings().AIConnector {
		return "The AI connector is off in YACM (Settings > AI).", true
	}
	var p struct {
		Filter  string `json:"filter"`
		Session string `json:"session"`
		Command string `json:"command"`
		Timeout int    `json:"timeout_seconds"`
		Lines   int    `json:"lines"`
	}
	if len(args) > 0 {
		if err := json.Unmarshal(args, &p); err != nil {
			return "invalid arguments: " + err.Error(), true
		}
	}
	switch name {
	case "current_session":
		return h.current(ctx)
	case "list_sessions":
		return h.list(p.Filter)
	case "open_session":
		return h.open(ctx, p.Session)
	case "run_command":
		return h.run(ctx, p.Command, p.Timeout)
	case "read_output":
		return h.read(p.Lines)
	case "close_session":
		if h.tab == nil {
			return "No session is open.", false
		}
		n := h.tab.node.Name
		h.audit("close_session", n, "", "done", "")
		h.unbindLocked()
		return "Left " + n + "; its tab stays open in YACM.", false
	}
	return "unknown tool", true
}

// aiSession says whether the assistant can use a session at all.
func aiSession(n *store.Node) bool {
	// Desktops, web pages and unknown types stay out.
	return n != nil && !n.IsGroup && n.Session != nil && store.AIProtocol(n.Session.Protocol)
}

func (h *mcpTools) path(n *store.Node) string {
	var parts []string
	for id, i := n.ParentID, 0; id != "" && i < 64; i++ {
		g, err := h.a.store.Get(id)
		if err != nil {
			break
		}
		parts = append([]string{g.Name}, parts...)
		id = g.ParentID
	}
	return strings.Join(append(parts, n.Name), "/")
}

type aiSessionInfo struct {
	ID       string `json:"id"`
	Path     string `json:"path"`
	Host     string `json:"host,omitempty"`
	Protocol string `json:"protocol"`
	Access   string `json:"access"`
}

func (h *mcpTools) sessions() []aiSessionInfo {
	var out []aiSessionInfo
	for _, n := range h.a.store.List() {
		if !aiSession(n) {
			continue
		}
		acc := h.a.store.AIAccess(n.ID)
		if acc == store.AINone {
			continue
		}
		host := n.Session.Host
		if n.Session.Protocol == store.ProtoSerial {
			host = ""
		}
		out = append(out, aiSessionInfo{ID: n.ID, Path: h.path(n), Host: host, Protocol: string(n.Session.Protocol), Access: acc})
	}
	return out
}

func (h *mcpTools) list(filter string) (string, bool) {
	f := strings.ToLower(strings.TrimSpace(filter))
	var out []aiSessionInfo
	for _, s := range h.sessions() {
		if f == "" || strings.Contains(strings.ToLower(s.Path+" "+s.Host), f) {
			out = append(out, s)
		}
	}
	h.audit("list_sessions", "", filter, "done", fmt.Sprintf("%d sessions", len(out)))
	if len(out) == 0 {
		return "No sessions are open to AI assistants" + map[bool]string{true: " that match", false: ""}[f != ""] + ". In YACM, a folder's AI access is set in its editor (Edit > General > AI assistants).", false
	}
	b, _ := json.MarshalIndent(out, "", " ")
	return string(b), false
}

// current binds the assistant to the tab the user looks at, as open does
// with a tab already open, and returns its screen.
func (h *mcpTools) current(ctx context.Context) (string, bool) {
	h.a.mcpMu.Lock()
	id := h.a.aiFocus
	h.a.mcpMu.Unlock()
	t, err := h.a.getTab(id)
	if err != nil {
		h.audit("current_session", "", "", "refused", "no session tab")
		return "The user is not looking at a session tab in YACM. Ask which device, or use list_sessions.", true
	}
	t.mu.Lock()
	node, state := t.node, t.state
	t.mu.Unlock()
	var pick *aiSessionInfo
	for _, s := range h.sessions() {
		if node != nil && s.ID == node.ID {
			pick = &s
			break
		}
	}
	if pick == nil {
		name := "this tab"
		if node != nil {
			name = node.Name
		}
		h.audit("current_session", name, "", "refused", "not open to AI assistants")
		return fmt.Sprintf("The user looks at %s, which AI assistants may not use: the session or its group gives them no access (in YACM: AI assistants may run, in Edit > Connection or Edit group and defaults), or it is not a saved SSH, telnet, serial or IPMI session. Tell the user.", name), true
	}
	if state != "connected" {
		return fmt.Sprintf("%s is not connected: ask the user to reconnect its tab.", pick.Path), true
	}
	h.unbindLocked()
	h.tab, h.access = t, pick.Access
	h.tap = newAITap()
	if screen, err := h.a.askUI(ctx, "ai:screen", map[string]string{"tabId": t.id}, 3*time.Second); err == nil {
		h.tap.seed(screen)
	}
	t.mu.Lock()
	t.ai = h.tap
	t.mu.Unlock()
	h.a.emit("ai:session", map[string]any{"tabId": t.id, "client": h.client, "on": true})
	h.audit("current_session", pick.Path, "", "done", "")
	host := ""
	if pick.Host != "" {
		host = ", host " + pick.Host
	}
	return fmt.Sprintf("Working in the tab of %s (%s%s, access: %s), which the user looks at. What the tab shows:\n%s", pick.Path, pick.Protocol, host, pick.Access, h.tap.text(80)), false
}

func (h *mcpTools) open(ctx context.Context, which string) (string, bool) {
	which = strings.TrimSpace(which)
	var pick *aiSessionInfo
	for _, s := range h.sessions() {
		if s.ID == which || strings.EqualFold(s.Path, which) {
			pick = &s
			break
		}
	}
	if pick == nil {
		for _, s := range h.sessions() {
			if strings.EqualFold(s.Path[strings.LastIndex(s.Path, "/")+1:], which) {
				if pick != nil {
					return fmt.Sprintf("More than one session is called %q: use the id or the folder path.", which), true
				}
				pick = &s
			}
		}
	}
	if pick == nil {
		h.audit("open_session", which, "", "refused", "no such session open to AI assistants")
		return fmt.Sprintf("No session %q that AI assistants may use (list_sessions shows them).", which), true
	}
	h.unbindLocked()

	// A connected tab of the session, or a new one the UI opens.
	t := h.a.connectedTab(pick.ID)
	reused := t != nil
	if t == nil {
		id, err := h.a.askUIOpen(ctx, pick.ID)
		if err != nil {
			h.audit("open_session", pick.Path, "", "failed", err.Error())
			return "YACM could not open the session: " + err.Error(), true
		}
		if t, err = h.a.waitConnected(ctx, id, 2*time.Minute); err != nil {
			h.audit("open_session", pick.Path, "", "failed", err.Error())
			return "The session did not connect: " + err.Error(), true
		}
	}
	h.tab, h.access = t, pick.Access
	h.tap = newAITap()
	h.tap.reset()
	t.mu.Lock()
	t.ai = h.tap
	t.mu.Unlock()
	h.a.emit("ai:session", map[string]any{"tabId": t.id, "client": h.client, "on": true})
	h.audit("open_session", pick.Path, "", "done", "")
	if reused {
		// The user's tab: nothing is typed into it until a command comes.
		return fmt.Sprintf("Working in the open tab of %s (%s, access: %s).", pick.Path, pick.Protocol, pick.Access), false
	}
	// Whatever the device prints in the next moment (a banner, the prompt);
	// an Enter brings the prompt if it came before the tab was watched.
	out := h.tap.waitQuiet(ctx, 700*time.Millisecond, 2*time.Second)
	if strings.TrimSpace(out) == "" {
		_ = h.a.writeTab(t, "\r")
		out = h.tap.waitQuiet(ctx, 500*time.Millisecond, 3*time.Second)
	}
	return fmt.Sprintf("Connected to %s (%s, access: %s).\n%s", pick.Path, pick.Protocol, pick.Access, out), false
}

func (h *mcpTools) unbind() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.unbindLocked()
}

func (h *mcpTools) unbindLocked() {
	if h.tab == nil {
		return
	}
	h.tab.mu.Lock()
	if h.tab.ai == h.tap {
		h.tab.ai = nil
	}
	h.tab.mu.Unlock()
	h.a.emit("ai:session", map[string]any{"tabId": h.tab.id, "on": false})
	h.tab, h.tap = nil, nil
}

// readOnlyCommand says whether a read-only session takes a command:
// show, display, get and similar, ping and traceroute, paging settings;
// no chaining, redirection or substitution.
var readOnlyCommand = regexp.MustCompile(`(?i)^\s*(show|sh|sho|display|dis|disp|get|ping|traceroute|tracert|trace|mtr|terminal\s+(length|width|pager)|screen-length\s+0|set\s+cli\s+screen-length|who|whoami|uptime|hostname|date|dir|more\s+[\w:/.-]+|ip\s+(addr|address|route|link|neigh)(\s+show)?|ifconfig|uname|df|free|netstat|ss|arp|nslookup|dig|host)\b`)

var unsafeShell = regexp.MustCompile("[;&><`$\\\\]|\\|\\|")

func readOnly(cmd string) bool {
	c := strings.TrimSpace(cmd)
	if c == "" || !readOnlyCommand.MatchString(c) || unsafeShell.MatchString(c) {
		return false
	}
	// A pipe only to the output filters of network devices.
	for _, part := range strings.Split(c, "|")[1:] {
		f := strings.Fields(part)
		if len(f) == 0 {
			return false
		}
		switch strings.ToLower(f[0]) {
		case "include", "inc", "i", "exclude", "exc", "e", "begin", "b", "section", "sec", "s", "count", "match", "except", "find", "grep", "no-more", "display", "json", "head", "tail", "last", "wc", "sort", "uniq":
		default:
			return false
		}
	}
	return true
}

func (h *mcpTools) run(ctx context.Context, command string, timeout int) (string, bool) {
	if h.tab == nil {
		return "No session is open: use open_session first.", true
	}
	t := h.tab
	t.mu.Lock()
	state := t.state
	t.mu.Unlock()
	if state != "connected" {
		h.unbindLocked()
		return "The session is no longer connected; open it again.", true
	}
	var lines []string
	for _, l := range strings.Split(strings.ReplaceAll(command, "\r\n", "\n"), "\n") {
		if strings.TrimSpace(l) != "" {
			lines = append(lines, strings.TrimRight(l, " \t"))
		}
	}
	if len(lines) == 0 {
		return "No command.", true
	}
	if len(lines) > 200 {
		return "At most 200 commands at once.", true
	}
	for _, l := range lines {
		if strings.ContainsAny(l, "\x00\x03\x04\x1a\x1b") {
			return "Commands may not hold control characters.", true
		}
	}
	all := strings.Join(lines, "\n")
	var other []string
	for _, l := range lines {
		if !readOnly(l) {
			other = append(other, l)
		}
	}
	decision := "allowed"
	if len(other) > 0 {
		if h.access != store.AIApprove {
			h.audit("run_command", t.node.Name, all, "refused", "read-only session")
			return fmt.Sprintf("Refused: the session is read-only for AI assistants, and these are not show commands: %s. Ask the user to run them, or to give the folder \"with approval\" access.", strings.Join(other, "; ")), true
		}
		ans, err := h.a.ask(ctx, map[string]any{"kind": "aiapprove", "tabId": t.id, "session": t.node.Name, "client": h.client, "commands": lines})
		if err != nil || !ans.Accept {
			h.audit("run_command", t.node.Name, all, "denied", "")
			return "The user did not approve these commands.", true
		}
		decision = "approved"
	}
	if timeout <= 0 {
		timeout = 30
	}
	wait := time.Duration(min(timeout, 300)) * time.Second
	t.aiRun.Lock()
	defer t.aiRun.Unlock()
	var out strings.Builder
	for _, l := range lines {
		h.tap.reset()
		_ = h.a.writeTab(t, l+"\r")
		got, done := h.tap.waitPrompt(ctx, wait, func() { _ = h.a.writeTab(t, " ") })
		out.WriteString(got)
		if !done {
			out.WriteString(fmt.Sprintf("\n[YACM: no prompt after %s; the command may still be running]\n", wait))
			break
		}
	}
	res := out.String()
	h.audit("run_command", t.node.Name, all, decision, fmt.Sprintf("%d bytes", len(res)))
	const most = 100 << 10
	if len(res) > most {
		res = res[:most] + "\n[YACM: output cut at 100 KB; narrow the command with a filter]\n"
	}
	return res, false
}

func (h *mcpTools) read(n int) (string, bool) {
	if h.tab == nil {
		return "No session is open: use open_session first.", true
	}
	if n <= 0 {
		n = 50
	}
	n = min(n, 1000)
	h.audit("read_output", h.tab.node.Name, "", "done", fmt.Sprintf("%d lines", n))
	return h.tap.text(n), false
}

// audit writes one line to mcp-audit.log.
func (h *mcpTools) audit(tool, session, detail, decision, note string) {
	aiAudit(h.a, h.client, tool, session, detail, decision, note)
}

// ---- The tab side ----

// aiTap collects what a tab prints while an assistant works with it, as
// lines of plain text (carriage returns, backspaces and pagers that erase
// themselves are applied, as in a capture).
type aiTap struct {
	mu     sync.Mutex
	strip  expect.Stripper
	lines  []string // finished lines since the assistant opened the tab
	cur    int      // index in lines where the last command's output starts
	line   []byte   // the unfinished line
	cr     bool
	last   time.Time
	pager  bool // a pager waits for a key
	notify chan struct{}
}

func newAITap() *aiTap { return &aiTap{notify: make(chan struct{}, 1)} }

const aiKeepLines = 5000

func (p *aiTap) feed(b []byte) {
	p.mu.Lock()
	for _, ch := range p.strip.Strip(cursorBack(b)) {
		switch {
		case ch == '\n':
			p.lines = append(p.lines, strings.TrimRight(string(p.line), " \t"))
			p.line = p.line[:0]
			p.cr = false
		case ch == '\r':
			p.cr = true
		default:
			if p.cr {
				p.line = p.line[:0]
				p.cr = false
			}
			switch {
			case ch == '\b' || ch == 0x7f:
				if len(p.line) > 0 {
					p.line = p.line[:len(p.line)-1]
				}
			case ch >= 0x20 || ch == '\t':
				p.line = append(p.line, ch)
			}
		}
	}
	if extra := len(p.lines) - aiKeepLines; extra > 0 {
		p.lines = append([]string(nil), p.lines[extra:]...)
		p.cur = max(0, p.cur-extra)
	}
	partial := strings.TrimSpace(string(p.line))
	if len(partial) < 60 && (pagerRe.MatchString(partial) || anyKeyRe.MatchString(partial)) {
		p.line = p.line[:0]
		p.pager = true
	}
	p.last = time.Now()
	p.mu.Unlock()
	select {
	case p.notify <- struct{}{}:
	default:
	}
}

// anyKeyRe is a pager that does not draw dashes.
var anyKeyRe = regexp.MustCompile(`(?i)(press any key to continue|--\s*more\s*--|lines \d+-\d+)[^\n]{0,20}$`)

// seed puts what the tab already shows (plain text) before what comes.
func (p *aiTap) seed(text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) > aiKeepLines {
		lines = lines[len(lines)-aiKeepLines:]
	}
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " \t")
	}
	// The last line is the prompt the device is waiting at.
	if n := len(lines); n > 0 {
		p.line = append(p.line[:0], lines[n-1]...)
		lines = lines[:n-1]
	}
	p.lines = append(lines, p.lines...)
	p.cur = len(p.lines)
}

// reset starts the output of a new command.
func (p *aiTap) reset() {
	p.mu.Lock()
	p.cur = len(p.lines)
	p.pager = false
	p.mu.Unlock()
}

func maskLines(lines []string, partial string) string {
	out := make([]string, 0, len(lines)+1)
	for _, l := range lines {
		out = append(out, logmask.Line(l))
	}
	if partial != "" {
		out = append(out, logmask.Line(partial))
	}
	return strings.Join(out, "\n")
}

// text returns the last n lines, masked.
func (p *aiTap) text(n int) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	l := p.lines
	if len(l) > n {
		l = l[len(l)-n:]
	}
	return maskLines(l, strings.TrimRight(string(p.line), " "))
}

// output returns what came since reset, masked.
func (p *aiTap) output() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return maskLines(p.lines[p.cur:], strings.TrimRight(string(p.line), " "))
}

// waitQuiet waits until some output came and stayed quiet for quiet, at
// most most, and returns the output since reset.
func (p *aiTap) waitQuiet(ctx context.Context, quiet, most time.Duration) string {
	end := time.Now().Add(most)
	for time.Now().Before(end) {
		p.mu.Lock()
		got := len(p.lines) > p.cur || len(p.line) > 0
		last := p.last
		p.mu.Unlock()
		if got && time.Since(last) >= quiet {
			break
		}
		select {
		case <-ctx.Done():
			return ""
		case <-p.notify:
		case <-time.After(100 * time.Millisecond):
		}
	}
	return p.output()
}

// waitPrompt waits until the command's output ends with a prompt that has
// stayed the last thing printed for a moment, answering pagers with more().
// It returns the output and whether the prompt came.
func (p *aiTap) waitPrompt(ctx context.Context, most time.Duration, more func()) (string, bool) {
	end := time.Now().Add(most)
	for time.Now().Before(end) {
		p.mu.Lock()
		pager := p.pager
		p.pager = false
		echoed := len(p.lines) > p.cur // the echo of the command is a line
		prompt := echoed && looksLikePrompt(strings.TrimSpace(string(p.line)))
		quiet := time.Since(p.last)
		p.mu.Unlock()
		if pager {
			more()
		} else if prompt && quiet >= captureQuiet {
			return p.output(), true
		}
		select {
		case <-ctx.Done():
			return p.output(), false
		case <-p.notify:
		case <-time.After(100 * time.Millisecond):
		}
	}
	return p.output(), false
}

// connectedTab returns a connected terminal tab of a session, if there is
// one.
func (a *App) connectedTab(nodeID string) *tab {
	a.tabsMu.Lock()
	defer a.tabsMu.Unlock()
	for _, t := range a.tabs {
		t.mu.Lock()
		ok := t.node != nil && t.node.ID == nodeID && t.state == "connected"
		_, desktop := t.conn.(*desktopConn)
		t.mu.Unlock()
		if ok && !desktop {
			return t
		}
	}
	return nil
}

// askUIOpen has the UI open a session in a new tab and returns the tab id.
func (a *App) askUIOpen(ctx context.Context, nodeID string) (string, error) {
	tabID, err := a.askUI(ctx, "ai:open", map[string]string{"nodeId": nodeID}, 30*time.Second)
	if err == nil && tabID == "" {
		err = errors.New("the session was not opened")
	}
	return tabID, err
}

// askUI sends the UI an event with an id and waits for its answer
// (AIOpened, AIScreen).
func (a *App) askUI(ctx context.Context, event string, data map[string]string, most time.Duration) (string, error) {
	id := store.NewID()
	ch := make(chan string, 1)
	a.mcpMu.Lock()
	if a.mcpOpens == nil {
		a.mcpOpens = map[string]chan string{}
	}
	a.mcpOpens[id] = ch
	a.mcpMu.Unlock()
	defer func() {
		a.mcpMu.Lock()
		delete(a.mcpOpens, id)
		a.mcpMu.Unlock()
	}()
	data["id"] = id
	a.emit(event, data)
	select {
	case answer := <-ch:
		return answer, nil
	case <-ctx.Done():
		return "", ctx.Err()
	case <-time.After(most):
		return "", errors.New("YACM's window did not answer")
	}
}

// AIScreen is the UI's answer to "ai:screen": what a tab shows.
func (a *App) AIScreen(id, text string) { a.AIOpened(id, text) }

// AIFocus is the UI saying which terminal tab the user looks at: the one
// current_session uses. An agent's own tab does not count.
func (a *App) AIFocus(tabID string) {
	a.mcpMu.Lock()
	a.aiFocus = tabID
	a.mcpMu.Unlock()
}

// AIOpened is the UI saying which tab it opened for an assistant ("" if
// it did not).
func (a *App) AIOpened(id, tabID string) {
	a.mcpMu.Lock()
	ch := a.mcpOpens[id]
	a.mcpMu.Unlock()
	if ch != nil {
		select {
		case ch <- tabID:
		default:
		}
	}
}

// waitConnected waits for a tab to connect.
func (a *App) waitConnected(ctx context.Context, tabID string, most time.Duration) (*tab, error) {
	end := time.Now().Add(most)
	for time.Now().Before(end) {
		if t, err := a.getTab(tabID); err == nil {
			t.mu.Lock()
			st := t.state
			t.mu.Unlock()
			switch st {
			case "connected":
				return t, nil
			case "error", "closed":
				return nil, fmt.Errorf("the connection ended (%s)", st)
			}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	return nil, errors.New("timed out")
}

// MCPInfo tells the settings how an assistant starts the connector.
type MCPInfo struct {
	Command string   `json:"command"`
	Args    []string `json:"args"`
	Running bool     `json:"running"`
	Audit   string   `json:"audit"`
}

// AIConnectorInfo returns the command for the assistant's configuration.
func (a *App) AIConnectorInfo() MCPInfo {
	exe, _ := os.Executable()
	if p, err := filepath.EvalSymlinks(exe); err == nil {
		exe = p
	}
	if p := storeAlias(); p != "" {
		exe = p
	}
	a.mcpMu.Lock()
	running := a.mcp != nil
	a.mcpMu.Unlock()
	return MCPInfo{Command: exe, Args: []string{"mcp"}, Running: running, Audit: filepath.Join(a.mcpDir(), mcpAudit)}
}

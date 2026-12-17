// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package core

// The AI chat beside a terminal tab: the user's own API key (in the vault)
// for Anthropic, OpenAI or a server speaking the OpenAI API. The model sees
// what the tab printed and runs commands in it: show commands directly when
// the session or its group lets AI assistants read (AI assistants may run),
// anything else only after the user clicks Run in the chat. Passwords never
// reach it; secrets in the output are masked. Every command goes to the audit
// log (mcp-audit.log).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/yacm-app/yacm/internal/aichat"
	"github.com/yacm-app/yacm/internal/store"
)

const aiKeyPrefix = "aichat-key:"

// aiHTTP is the client the chat uses (a variable for the tests).
var aiHTTP = &http.Client{Timeout: 10 * time.Minute}

// chat is the conversation of one tab.
type chat struct {
	mu      sync.Mutex
	history []aichat.Message
	cancel  context.CancelFunc
	approve map[string]chan bool
	tap     *aiTap
	busy    bool
	gen     int        // New chat counts up; an answer still running is dropped
	run     sync.Mutex // one command at a time: the AI's or an Insert
}

// add appends to the conversation unless it was started over since gen.
func (c *chat) add(gen int, m aichat.Message) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gen != gen {
		return false
	}
	c.history = append(c.history, m)
	return true
}

type chatState struct {
	mu    sync.Mutex
	chats map[string]*chat // tab id
}

func (a *App) chatOf(tabID string) *chat {
	a.chats.mu.Lock()
	defer a.chats.mu.Unlock()
	if a.chats.chats == nil {
		a.chats.chats = map[string]*chat{}
	}
	c := a.chats.chats[tabID]
	if c == nil {
		c = &chat{approve: map[string]chan bool{}}
		a.chats.chats[tabID] = c
	}
	return c
}

// AIChatInfo is what the chat panel and Settings show.
type AIChatInfo struct {
	Providers   []store.AIProvider `json:"providers"`
	Keys        map[string]bool    `json:"keys"`     // provider ID: its key is in the vault
	Provider    string             `json:"provider"` // what a new chat starts with
	Model       string             `json:"model"`
	VaultLocked bool               `json:"vaultLocked"`
	Ready       bool               `json:"ready"` // a provider that can answer, with a model
}

// aiProviders are the providers set up. Test builds before 1.3.0
// kept one provider's kind in aiChatProvider: it becomes a provider whose
// ID is the kind, so its key in the vault is found.
func aiProviders(st store.Settings) []store.AIProvider {
	if len(st.AIProviders) > 0 {
		return st.AIProviders
	}
	switch st.AIChatProvider {
	case aichat.Anthropic, aichat.OpenAI, aichat.Compatible:
		var models []string
		if st.AIChatModel != "" {
			models = []string{st.AIChatModel}
		}
		return []store.AIProvider{{ID: st.AIChatProvider, Kind: st.AIChatProvider, Models: models}}
	}
	return nil
}

// aiChoice is the provider and model to use: the one asked for if it is
// set up, else the default, else the first provider that can answer.
func (a *App) aiChoice(providerID, model string) (store.AIProvider, string, bool) {
	st := a.store.Settings()
	list := aiProviders(st)
	usable := func(p store.AIProvider) bool {
		return p.Kind == aichat.Compatible || a.vault.Has(aiKeyPrefix+p.ID)
	}
	for _, want := range [][2]string{{providerID, model}, {st.AIChatProvider, st.AIChatModel}} {
		for _, p := range list {
			if p.ID == want[0] && want[1] != "" && usable(p) {
				return p, want[1], true
			}
		}
	}
	for _, p := range list {
		if len(p.Models) > 0 && usable(p) {
			return p, p.Models[0], true
		}
	}
	return store.AIProvider{}, "", false
}

// providerName is how a provider is shown.
func providerName(p store.AIProvider) string {
	if p.Name != "" {
		return p.Name
	}
	switch p.Kind {
	case aichat.Anthropic:
		return "Anthropic"
	case aichat.OpenAI:
		return "OpenAI"
	}
	return "OpenAI-compatible"
}

// AIChatInfo returns the providers set up, which have a key, and the
// default provider and model.
func (a *App) AIChatInfo() AIChatInfo {
	st := a.store.Settings()
	info := AIChatInfo{Providers: aiProviders(st), Keys: map[string]bool{}, VaultLocked: !a.vault.Unlocked()}
	if info.Providers == nil {
		info.Providers = []store.AIProvider{}
	}
	for _, p := range info.Providers {
		info.Keys[p.ID] = a.vault.Has(aiKeyPrefix + p.ID)
	}
	if p, m, ok := a.aiChoice("", ""); ok {
		info.Provider, info.Model, info.Ready = p.ID, m, true
	}
	return info
}

// AIChatSaveKey keeps the API key of a provider in the vault ("" removes
// it). id is the provider's ID, also for one not saved in Settings yet.
func (a *App) AIChatSaveKey(id, key string) error {
	if !a.vault.Unlocked() {
		return errors.New("unlock the vault first: the API key is kept in it")
	}
	if id == "" || strings.ContainsAny(id, ":/\\") {
		return errors.New("no such provider")
	}
	return a.vault.Set(aiKeyPrefix+id, strings.TrimSpace(key))
}

// aiForgetKeys removes the keys of providers no longer set up.
func (a *App) aiForgetKeys(st store.Settings) {
	if !a.vault.Unlocked() || (len(st.AIProviders) == 0 && st.AIChatProvider != "") {
		return // a test build's provider still uses its key
	}
	keep := map[string]bool{}
	for _, p := range st.AIProviders {
		keep[aiKeyPrefix+p.ID] = true
	}
	gone := map[string]string{}
	for _, k := range a.vault.Keys(aiKeyPrefix) {
		if !keep[k] {
			gone[k] = ""
		}
	}
	if len(gone) > 0 {
		_ = a.vault.SetMany(gone)
	}
}

func (a *App) aiClient(p store.AIProvider, key string) (*aichat.Client, error) {
	if key == "" {
		key = a.secret(aiKeyPrefix + p.ID)
	}
	if key == "" && p.Kind != aichat.Compatible {
		if !a.vault.Unlocked() {
			return nil, errors.New("unlock the vault: the API key is kept in it")
		}
		return nil, fmt.Errorf("%s has no API key: add it in Settings > AI", providerName(p))
	}
	return aichat.New(aichat.Config{Kind: p.Kind, URL: p.URL, Key: key}, aiHTTP)
}

// AIChatModels lists the models a provider offers: kind and url as in the
// Settings form, the key typed there or, when empty, the one saved for id.
func (a *App) AIChatModels(kind, url, id, key string) ([]string, error) {
	c, err := a.aiClient(store.AIProvider{ID: id, Kind: kind, URL: strings.TrimSpace(url)}, strings.TrimSpace(key))
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return c.Models(ctx)
}

// AIChatOpen starts watching a tab for the chat; screen is what the tab
// shows now (the frontend's terminal buffer), so the model sees it too.
func (a *App) AIChatOpen(tabID, screen string) error {
	t, err := a.getTab(tabID)
	if err != nil {
		return err
	}
	c := a.chatOf(tabID)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.tap == nil {
		c.tap = newAITap()
		c.tap.seed(screen)
		t.mu.Lock()
		t.chat = c.tap
		t.mu.Unlock()
	}
	return nil
}

// AIChatReset starts a new conversation in a tab.
func (a *App) AIChatReset(tabID string) {
	c := a.chatOf(tabID)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cancel != nil {
		c.cancel()
	}
	c.history = nil
	c.gen++
	c.busy, c.cancel = false, nil
	for id, ch := range c.approve {
		delete(c.approve, id)
		close(ch)
	}
}

// AIChatStop stops the answer being written.
func (a *App) AIChatStop(tabID string) {
	c := a.chatOf(tabID)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cancel != nil {
		c.cancel()
	}
}

// AIChatApprove answers a command the model asked to run.
func (a *App) AIChatApprove(tabID, callID string, run bool) {
	c := a.chatOf(tabID)
	c.mu.Lock()
	ch := c.approve[callID]
	delete(c.approve, callID)
	c.mu.Unlock()
	if ch != nil {
		ch <- run
	}
}

// chatTap is the chat's watch on a tab, if it has a chat (a reconnected
// tab keeps it).
func (a *App) chatTap(tabID string) *aiTap {
	a.chats.mu.Lock()
	c := a.chats.chats[tabID]
	a.chats.mu.Unlock()
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.tap
}

// chatClosed forgets a tab's conversation (the tab closed).
func (a *App) chatClosed(tabID string) {
	a.chats.mu.Lock()
	c := a.chats.chats[tabID]
	delete(a.chats.chats, tabID)
	a.chats.mu.Unlock()
	if c != nil {
		c.mu.Lock()
		if c.cancel != nil {
			c.cancel()
		}
		c.mu.Unlock()
	}
}

// chatSay sends an event of the conversation gen, unless it was started
// over since.
func (a *App) chatSay(c *chat, gen int, tabID, kind string, data map[string]any) {
	c.mu.Lock()
	live := c.gen == gen
	c.mu.Unlock()
	if live {
		a.chatEmit(tabID, kind, data)
	}
}

func (a *App) chatEmit(tabID, kind string, data map[string]any) {
	if data == nil {
		data = map[string]any{}
	}
	data["tabId"], data["kind"] = tabID, kind
	a.emit("aichat", data)
}

var chatTools = []aichat.Tool{
	{Name: "run_command", Description: "Sends a command (or several, one per line) to the device in this tab and returns its output until the prompt comes back. What may run follows the session's setting AI assistants may run: nothing, show/display commands only, or show commands at once and the rest after the user clicks Run in the chat. Paging is answered by itself; secrets in the output are masked.",
		Schema: schema(`"command":{"type":"string","description":"The command; several lines run one after the other"},"timeout_seconds":{"type":"integer","description":"How long to wait for each command (default 30, at most 300)"}`, "command")},
	{Name: "read_output", Description: "Returns the last lines this tab printed (what the user sees and what came after), secrets masked.",
		Schema: schema(`"lines":{"type":"integer","description":"How many lines (default 100, at most 2000)"}`)},
	{Name: yacmHelpTool.Name, Description: yacmHelpDescription, Schema: yacmHelpTool.InputSchema},
}

func (a *App) chatSystem(t *tab, access string) string {
	n := t.node
	s := n.Session
	kind, host := "", ""
	if s != nil {
		kind, host = string(s.Protocol), s.Host
	}
	var b strings.Builder
	b.WriteString("You are the AI assistant inside YACM, a connection manager for network engineers. You help the user with the device in this terminal tab: troubleshooting, explaining output and configuration, and preparing changes.\n")
	fmt.Fprintf(&b, "The tab: session %q", n.Name)
	if p := a.store.GroupPath(n); len(p) > 0 {
		fmt.Fprintf(&b, " in folder %q", strings.Join(p, " / "))
	}
	if host != "" {
		fmt.Fprintf(&b, ", host %s", host)
	}
	if kind != "" {
		fmt.Fprintf(&b, ", %s", kind)
	}
	b.WriteString(".\n")
	// The model once listed commands in its answer and told the user to
	// click Run on them; Run only exists for a run_command call.
	// "include snmp|logging" reads to YACM as three pipes, so it is not sure
	// such a command only reads.
	const pipes = "YACM takes every | in a command as the start of a filter (include, exclude, section …), so a | inside a pattern, as in include snmp|logging, makes it no longer a show command; use one pattern per command instead.\n"
	switch access {
	case store.AIApprove:
		b.WriteString("To run a command, call run_command yourself. Show/display commands run at once; every other command waits until the user clicks Run in the chat. Never tell the user to run commands, click Run or send them, and do not list commands you could run with the tool instead. Code blocks are for commands the user asked to copy or for configuration to review.\n")
		b.WriteString(pipes)
	case store.AIRead:
		b.WriteString("To run a show/display command, call run_command yourself; never tell the user to run show commands. Other commands (configuration and anything that changes the device) may not run here: give them in a code block for the user to review; the user can insert them into the terminal.\n")
		b.WriteString(pipes)
	default:
		b.WriteString("You may not run commands in this tab: the user does not let AI assistants run commands in this session. Read what the tab shows with read_output, and give the commands that would help in code blocks; the user can insert them into the terminal.\n")
	}
	b.WriteString("Use read_output to see what the tab printed before you start. Never ask for passwords: YACM logs in and masks secrets as *****. Before a command that changes the device, say what it does and why; prefer the smallest change. Answer briefly, in the user's language, with commands in code blocks.\n")
	b.WriteString("For questions about YACM itself (where an option is, how to set something up, why YACM does something), call yacm_help: it searches YACM's own guide. Do not guess about YACM.\n")
	fmt.Fprintf(&b, "Today is %s.", time.Now().Format("2 January 2006"))
	return b.String()
}

// AIChatSend sends the user's message to a provider (its ID) and model;
// the answer comes as "aichat" events. The conversation can change model
// from one question to the next.
func (a *App) AIChatSend(tabID, text, providerID, model string) error {
	t, err := a.getTab(tabID)
	if err != nil {
		return err
	}
	p, model, ok := a.aiChoice(providerID, model)
	if !ok {
		return errors.New("set up the AI chat first: Settings > AI")
	}
	client, err := a.aiClient(p, "")
	if err != nil {
		return err
	}
	if err := a.AIChatOpen(tabID, ""); err != nil {
		return err
	}
	c := a.chatOf(tabID)
	c.mu.Lock()
	if c.busy {
		c.mu.Unlock()
		return errors.New("the AI is still answering: wait or press Stop")
	}
	ctx, cancel := context.WithCancel(context.Background())
	c.busy, c.cancel = true, cancel
	c.history = append(c.history, aichat.Message{Role: "user", Content: []aichat.Block{{Type: "text", Text: text}}})
	gen := c.gen
	c.mu.Unlock()
	go a.chatRun(ctx, t, c, gen, client, model, providerName(p))
	return nil
}

func (a *App) chatRun(ctx context.Context, t *tab, c *chat, gen int, client *aichat.Client, model, provider string) {
	defer func() {
		c.mu.Lock()
		if c.gen == gen {
			c.busy, c.cancel = false, nil
		}
		c.mu.Unlock()
	}()
	access := store.AINone
	if aiSession(t.node) {
		access = a.store.AIAccess(t.node.ID)
	}
	who := fmt.Sprintf("YACM chat (%s %s)", provider, model)
	for round := 0; round < 25; round++ {
		c.mu.Lock()
		c.history = trimHistory(c.history, 400_000)
		req := aichat.Request{Model: model, System: a.chatSystem(t, access), Messages: append([]aichat.Message(nil), c.history...), Tools: chatTools}
		c.mu.Unlock()
		msg, _, err := client.Send(ctx, req, func(s string) { a.chatSay(c, gen, t.id, "text", map[string]any{"text": s}) })
		if err != nil {
			if ctx.Err() != nil {
				a.chatSay(c, gen, t.id, "done", map[string]any{"stopped": true})
			} else {
				a.chatSay(c, gen, t.id, "error", map[string]any{"message": err.Error()})
			}
			// The question stays; an answer cut short does not.
			return
		}
		fixCallIDs(&msg)
		if !c.add(gen, msg) {
			return
		}
		var results []aichat.Block
		for _, b := range msg.Content {
			if b.Type != "tool_use" {
				continue
			}
			out, isErr := a.chatTool(ctx, t, c, gen, access, who, b)
			if strings.TrimSpace(out) == "" {
				out = "(no output)"
			}
			results = append(results, aichat.Block{Type: "tool_result", ID: b.ID, Text: out, IsError: isErr})
		}
		if len(results) == 0 {
			a.chatSay(c, gen, t.id, "done", nil)
			return
		}
		if !c.add(gen, aichat.Message{Role: "user", Content: results}) {
			return
		}
		if ctx.Err() != nil {
			a.chatSay(c, gen, t.id, "done", map[string]any{"stopped": true})
			return
		}
	}
	a.chatSay(c, gen, t.id, "error", map[string]any{"message": "The AI used 25 steps without finishing; ask it to go on if needed."})
}

var callIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,40}$`)

// fixCallIDs gives tool calls an ID every provider takes (some servers send
// none), so the conversation can move to another provider.
func fixCallIDs(m *aichat.Message) {
	for i := range m.Content {
		if b := &m.Content[i]; b.Type == "tool_use" && !callIDRe.MatchString(b.ID) {
			b.ID = fmt.Sprintf("call_%s", strings.ReplaceAll(store.NewID(), "-", "")[:20])
		}
	}
}

// trimHistory drops the oldest turns while the conversation is longer than
// most characters; it always starts with a question of the user.
func trimHistory(h []aichat.Message, most int) []aichat.Message {
	size := func() int {
		n := 0
		for _, m := range h {
			for _, b := range m.Content {
				n += len(b.Text) + len(b.Input)
			}
		}
		return n
	}
	for len(h) > 2 && size() > most {
		h = h[1:]
		for len(h) > 1 && !(h[0].Role == "user" && len(h[0].Content) > 0 && h[0].Content[0].Type == "text") {
			h = h[1:]
		}
	}
	return h
}

func (a *App) chatTool(ctx context.Context, t *tab, c *chat, gen int, access, who string, b aichat.Block) (string, bool) {
	var p struct {
		Command string `json:"command"`
		Timeout int    `json:"timeout_seconds"`
		Lines   int    `json:"lines"`
	}
	_ = json.Unmarshal(b.Input, &p)
	switch b.Name {
	case "read_output":
		n := p.Lines
		if n <= 0 {
			n = 100
		}
		n = min(n, 2000)
		a.chatSay(c, gen, t.id, "tool", map[string]any{"callId": b.ID, "name": "read_output", "status": "done", "detail": fmt.Sprintf("%d lines", n)})
		aiAudit(a, who, "read_output", t.node.Name, "", "done", fmt.Sprintf("%d lines", n))
		return c.tap.text(n), false
	case "run_command":
		return a.chatRunCommand(ctx, t, c, gen, access, who, b.ID, p.Command, p.Timeout)
	case "yacm_help":
		a.chatSay(c, gen, t.id, "tool", map[string]any{"callId": b.ID, "name": "yacm_help", "status": "done"})
		return yacmHelp(b.Input)
	}
	return "unknown tool " + b.Name, true
}

func (a *App) chatRunCommand(ctx context.Context, t *tab, c *chat, gen int, access, who, callID, command string, timeout int) (string, bool) {
	t.mu.Lock()
	state := t.state
	t.mu.Unlock()
	if state != "connected" {
		return "The session in this tab is not connected; ask the user to reconnect.", true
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
	// "AI assistants may run" means the same here as for agents and the AI
	// connector: Nothing runs nothing, show commands only runs show
	// commands only, and only the third level asks the user for the rest.
	ask := false
	var other []string
	for _, l := range lines {
		if !readOnly(l) {
			other = append(other, l)
		}
	}
	if access == store.AINone || access == store.AIRead && len(other) > 0 {
		note := "no access"
		if access == store.AIRead {
			note = "show commands only"
		}
		aiAudit(a, who, "run_command", t.node.Name, all, "refused", note)
		nodeID := ""
		if aiSession(t.node) {
			nodeID = t.node.ID
		}
		a.chatSay(c, gen, t.id, "tool", map[string]any{"callId": callID, "name": "run_command", "status": "refused", "commands": lines, "access": access, "nodeId": nodeID})
		if access == store.AIRead {
			return fmt.Sprintf("Not run: in this session AI assistants may run show commands only, and these are not: %s. Give them to the user in a code block to review; the user can insert them into the terminal. YACM showed the user where to change this.", strings.Join(other, "; ")), true
		}
		return "Not run: AI assistants may not run commands in this session (the user set \"AI assistants may run\" to Nothing). Give the commands in a code block instead; the user can insert them into the terminal. YACM showed the user where to change this.", true
	}
	ask = len(other) > 0
	decision := "allowed"
	if ask {
		ch := make(chan bool, 1)
		c.mu.Lock()
		c.approve[callID] = ch
		c.mu.Unlock()
		a.chatSay(c, gen, t.id, "approve", map[string]any{"callId": callID, "commands": lines})
		var run bool
		select {
		case run = <-ch:
		case <-ctx.Done():
		case <-time.After(30 * time.Minute):
		}
		c.mu.Lock()
		delete(c.approve, callID)
		c.mu.Unlock()
		if !run {
			aiAudit(a, who, "run_command", t.node.Name, all, "denied", "")
			a.chatSay(c, gen, t.id, "tool", map[string]any{"callId": callID, "name": "run_command", "status": "skipped", "commands": lines})
			return "The user did not run these commands.", true
		}
		decision = "approved"
	}
	a.chatSay(c, gen, t.id, "tool", map[string]any{"callId": callID, "name": "run_command", "status": "running", "commands": lines})
	if timeout <= 0 {
		timeout = 30
	}
	wait := time.Duration(min(timeout, 300)) * time.Second
	c.run.Lock()
	defer c.run.Unlock()
	t.aiRun.Lock()
	defer t.aiRun.Unlock()
	var out strings.Builder
	for _, l := range lines {
		c.tap.reset()
		_ = a.writeTab(t, l+"\r")
		got, done := c.tap.waitPrompt(ctx, wait, func() { _ = a.writeTab(t, " ") })
		out.WriteString(got)
		if !done {
			out.WriteString(fmt.Sprintf("\n[YACM: no prompt after %s; the command may still be running]\n", wait))
			break
		}
	}
	res := out.String()
	aiAudit(a, who, "run_command", t.node.Name, all, decision, fmt.Sprintf("%d bytes", len(res)))
	a.chatSay(c, gen, t.id, "tool", map[string]any{"callId": callID, "name": "run_command", "status": "done", "commands": lines, "bytes": len(res)})
	const most = 40 << 10
	if len(res) > most {
		res = res[:most] + "\n[YACM: output cut at 40 KB; narrow the command with a filter]\n"
	}
	return res, false
}

// AIInsert tells how the lines of a code block went to the terminal.
type AIInsert struct {
	Sent     int    `json:"sent"`
	Left     int    `json:"left"`     // lines not sent
	Question string `json:"question"` // the device asks this (sending stopped)
	Timeout  bool   `json:"timeout"`  // no prompt came back (sending stopped)
}

// AIChatInsert sends the lines of a code block from the chat to its tab,
// one at a time, each after the prompt came back. Pagers are answered, so
// a --More-- does not take the first letter of the next line, as it does
// when the lines are pasted at once. A question from the device (copy's
// "Destination filename?", [confirm]) stops it: the user answers it.
func (a *App) AIChatInsert(tabID, text string) (AIInsert, error) {
	t, err := a.getTab(tabID)
	if err != nil {
		return AIInsert{}, err
	}
	var lines []string
	for _, l := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if strings.TrimSpace(l) != "" {
			lines = append(lines, strings.TrimRight(l, " \t\r"))
		}
	}
	if err := a.AIChatOpen(tabID, ""); err != nil {
		return AIInsert{}, err
	}
	c := a.chatOf(tabID)
	c.run.Lock()
	defer c.run.Unlock()
	t.aiRun.Lock()
	defer t.aiRun.Unlock()
	var res AIInsert
	for i, l := range lines {
		t.mu.Lock()
		connected := t.state == "connected"
		t.mu.Unlock()
		if !connected {
			return res, errors.New("the session is not connected")
		}
		c.tap.reset()
		if err := a.writeTab(t, l+"\r"); err != nil {
			return res, err
		}
		res.Sent = i + 1
		q, ok := c.tap.waitReply(context.Background(), time.Minute, func() { _ = a.writeTab(t, " ") })
		if q != "" || !ok {
			res.Left, res.Question, res.Timeout = len(lines)-i-1, q, q == "" && !ok
			break
		}
	}
	return res, nil
}

// questionRe is a device asking something: copy's "Destination filename
// [startup-config]?", "[confirm]", "(y/n)", "Password:".
var questionRe = regexp.MustCompile(`(?i)(\?|\[confirm\]|\[y(es)?/n(o)?\]|\(y(es)?/n(o)?\)|:)\s*$`)

// waitReply waits for the prompt after a command, answering pagers. It
// returns the question when the device asks one instead, and false when
// neither came within most.
func (p *aiTap) waitReply(ctx context.Context, most time.Duration, more func()) (string, bool) {
	end := time.Now().Add(most)
	for time.Now().Before(end) {
		p.mu.Lock()
		pager := p.pager
		p.pager = false
		echoed := len(p.lines) > p.cur
		last := strings.TrimSpace(string(p.line))
		quiet := time.Since(p.last)
		p.mu.Unlock()
		switch {
		case pager:
			more()
		case echoed && quiet >= captureQuiet && looksLikePrompt(last):
			return "", true
		case echoed && quiet >= time.Second && last != "" && questionRe.MatchString(last):
			return last, false
		}
		select {
		case <-ctx.Done():
			return "", false
		case <-p.notify:
		case <-time.After(100 * time.Millisecond):
		}
	}
	return "", false
}

// aiAudit writes one line to mcp-audit.log (the MCP connector and the chat).
func aiAudit(a *App, client, tool, session, detail, decision, note string) {
	rec := map[string]any{"time": time.Now().UTC().Format(time.RFC3339), "client": client, "tool": tool, "decision": decision}
	if session != "" {
		rec["session"] = session
	}
	if detail != "" {
		rec["command"] = detail
	}
	if note != "" {
		rec["note"] = note
	}
	b, _ := json.Marshal(rec)
	f, err := os.OpenFile(filepath.Join(a.mcpDir(), mcpAudit), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(b, '\n'))
}

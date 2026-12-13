// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package core

// The AI chat beside a terminal tab: the user's own API key (in the vault)
// for Anthropic, OpenAI or a server speaking the OpenAI API. The model sees
// what the tab printed and runs commands in it: show commands directly when
// the folder lets AI assistants read (Edit group > AI assistants), anything
// else only after the user clicks Run in the chat. Passwords never reach
// it; secrets in the output are masked. Every command goes to the audit
// log (mcp-audit.log).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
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
	gen     int // New chat counts up; an answer still running is dropped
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
	Provider string `json:"provider"`
	Model    string `json:"model"`
	URL      string `json:"url"`
	HasKey   bool   `json:"hasKey"`
	// Keys tells which providers have a key in the vault.
	Keys        map[string]bool `json:"keys"`
	VaultLocked bool            `json:"vaultLocked"`
	Ready       bool            `json:"ready"` // provider, model and (where needed) a key
}

// AIChatInfo returns the chat's settings and whether a key is saved.
func (a *App) AIChatInfo() AIChatInfo {
	st := a.store.Settings()
	info := AIChatInfo{Provider: st.AIChatProvider, Model: st.AIChatModel, URL: st.AIChatURL, VaultLocked: !a.vault.Unlocked()}
	info.Keys = map[string]bool{}
	for _, p := range []string{aichat.Anthropic, aichat.OpenAI, aichat.Compatible} {
		info.Keys[p] = a.vault.Has(aiKeyPrefix + p)
	}
	info.HasKey = info.Keys[info.Provider]
	info.Ready = info.Provider != "" && info.Model != "" && (info.HasKey || info.Provider == aichat.Compatible)
	return info
}

// AIChatSaveKey keeps the API key of a provider in the vault ("" removes it).
func (a *App) AIChatSaveKey(provider, key string) error {
	if !a.vault.Unlocked() {
		return errors.New("unlock the vault first: the API key is kept in it")
	}
	if provider != aichat.Anthropic && provider != aichat.OpenAI && provider != aichat.Compatible {
		return errors.New("choose a provider first")
	}
	return a.vault.Set(aiKeyPrefix+provider, strings.TrimSpace(key))
}

func (a *App) aiClient(provider, url, key string) (*aichat.Client, error) {
	if key == "" && provider != "" {
		key = a.secret(aiKeyPrefix + provider)
	}
	if key == "" && provider != aichat.Compatible {
		if !a.vault.Unlocked() {
			return nil, errors.New("unlock the vault: the API key is kept in it")
		}
		return nil, errors.New("no API key: add one in Settings > Integrations > AI chat")
	}
	return aichat.New(aichat.Config{Kind: provider, URL: url, Key: key}, aiHTTP)
}

// AIChatModels lists the models a provider offers for the key (the saved
// one when key is empty).
func (a *App) AIChatModels(provider, url, key string) ([]string, error) {
	c, err := a.aiClient(provider, url, strings.TrimSpace(key))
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
	{Name: "run_command", Description: "Sends a command (or several, one per line) to the device in this tab and returns its output until the prompt comes back. Show/display commands run at once when the folder allows it; any other command waits until the user clicks Run in the chat. Paging is answered by itself; secrets in the output are masked.",
		Schema: schema(`"command":{"type":"string","description":"The command; several lines run one after the other"},"timeout_seconds":{"type":"integer","description":"How long to wait for each command (default 30, at most 300)"}`, "command")},
	{Name: "read_output", Description: "Returns the last lines this tab printed (what the user sees and what came after), secrets masked.",
		Schema: schema(`"lines":{"type":"integer","description":"How many lines (default 100, at most 2000)"}`)},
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
	switch access {
	case store.AIRead, store.AIApprove:
		b.WriteString("Show/display commands run at once; every other command needs the user's click on Run.\n")
	default:
		b.WriteString("Every command, show commands too, needs the user's click on Run, so ask for what you need in one go.\n")
	}
	b.WriteString("Use read_output to see what the tab printed before you start. Never ask for passwords: YACM logs in and masks secrets as *****. Before a command that changes the device, say what it does and why; prefer the smallest change. Answer briefly, in the user's language, with commands in code blocks.\n")
	fmt.Fprintf(&b, "Today is %s.", time.Now().Format("2 January 2006"))
	return b.String()
}

// AIChatSend sends the user's message; the answer comes as "aichat" events.
func (a *App) AIChatSend(tabID, text string) error {
	t, err := a.getTab(tabID)
	if err != nil {
		return err
	}
	st := a.store.Settings()
	if st.AIChatProvider == "" || st.AIChatModel == "" {
		return errors.New("set up the AI chat first: Settings > Integrations > AI chat")
	}
	client, err := a.aiClient(st.AIChatProvider, st.AIChatURL, "")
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
	go a.chatRun(ctx, t, c, gen, client, st.AIChatModel, st.AIChatProvider)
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
	ask := access == store.AINone
	for _, l := range lines {
		if !readOnly(l) {
			ask = true
		}
	}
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

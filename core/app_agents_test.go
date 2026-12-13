// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package core

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yacm-app/yacm/internal/fakedevice"
	"github.com/yacm-app/yacm/internal/mcp"
	"github.com/yacm-app/yacm/internal/store"
)

// The agent folder holds the instructions and YACM's MCP server in the form
// each agent reads.
func TestAgentFolder(t *testing.T) {
	a := newTestApp(t)
	dir, exe, err := a.agentFolder()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"claude-mcp.json", "copilot-mcp.json", filepath.Join(".gemini", "settings.json")} {
		b, err := os.ReadFile(filepath.Join(dir, f))
		if err != nil {
			t.Fatal(err)
		}
		var v struct {
			MCPServers map[string]struct {
				Command string   `json:"command"`
				Args    []string `json:"args"`
			} `json:"mcpServers"`
		}
		if err := json.Unmarshal(b, &v); err != nil || v.MCPServers["yacm"].Command != exe || strings.Join(v.MCPServers["yacm"].Args, " ") != "mcp" {
			t.Fatalf("%s: %s", f, b)
		}
	}
	for _, f := range []string{"AGENTS.md", "CLAUDE.md", "GEMINI.md"} {
		if b, _ := os.ReadFile(filepath.Join(dir, f)); !strings.Contains(string(b), "current_session") {
			t.Fatalf("%s: %s", f, b)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(dir, ".grok", "config.toml")); !strings.Contains(string(b), "command = '"+exe+"'") {
		t.Fatalf("grok: %s", b)
	}
	// Grok's rules go on a command line that cmd.exe may read.
	if strings.ContainsAny(agentRules, "%!^&|<>\"\n") {
		t.Fatal("agentRules has characters cmd.exe treats specially")
	}
}

// An agent is found where Settings say, on the PATH, or not at all; its tab
// runs it in the agent folder with its MCP arguments.
func TestAgentTab(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	a := newTestApp(t)
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	t.Setenv("HOME", t.TempDir())
	if _, err := a.AIAgentCheck("claude", ""); err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Fatalf("missing agent: %v", err)
	}
	fake := filepath.Join(bin, "claude")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\necho \"ARGS $* PWD $(pwd)\"\n/bin/sleep 5\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := a.AIAgents(); got[0].ID != "claude" || got[0].Path != fake || got[1].Path != "" {
		t.Fatalf("agents %+v", got)
	}
	st := a.store.Settings()
	st.AIAgentPaths = map[string]string{"codex": filepath.Join(bin, "nothing")}
	_ = a.store.SetSettings(st)
	if _, err := a.AIAgentCheck("codex", ""); err == nil || !strings.Contains(err.Error(), "was not found") {
		t.Fatalf("custom path: %v", err)
	}
	var mu sync.Mutex
	var out strings.Builder
	a.emitter = func(name string, data any) {
		if name == "tab:data" {
			b, _ := base64.StdEncoding.DecodeString(data.(map[string]string)["data"])
			mu.Lock()
			out.Write(b)
			mu.Unlock()
		}
	}
	if got := a.AIAgents(); !got[0].CanModel || got[0].Company != "Anthropic" || len(got[0].Models) == 0 || got[4].CanModel {
		t.Fatalf("models %+v", got)
	}
	for _, m := range []string{"opus; rm -rf /", "a b", "%PATH%"} {
		if _, err := a.Connect(ConnectRequest{Agent: "claude", AgentModel: m}); err == nil || !strings.Contains(err.Error(), "not a model name") {
			t.Fatalf("model %q: %v", m, err)
		}
	}
	if _, err := a.Connect(ConnectRequest{Agent: "grok", AgentModel: "x"}); err == nil {
		t.Fatal("a model for an agent without one")
	}
	id, err := a.Connect(ConnectRequest{Agent: "claude", AgentModel: "sonnet", Cols: 200, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	defer a.CloseTab(id)
	// pwd prints the real folder (on macOS /var is a link to /private/var).
	cwd, err := filepath.EvalSymlinks(filepath.Join(a.dataDir, "ai-agent"))
	if err != nil {
		t.Fatal(err)
	}
	want := "ARGS --mcp-config " + filepath.Join(a.dataDir, "ai-agent", "claude-mcp.json") + " --model sonnet PWD " + cwd
	deadline := time.Now().Add(10 * time.Second)
	for {
		mu.Lock()
		got := out.String()
		mu.Unlock()
		if strings.Contains(got, want) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("output %q, want %q", got, want)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if _, err := a.Connect(ConnectRequest{Agent: "nope"}); err == nil {
		t.Fatal("an unknown agent started")
	}
}

// current_session works on the tab the user looks at, with its screen, and
// refuses a session the group keeps from AI assistants.
func TestCurrentSession(t *testing.T) {
	a := newTestApp(t)
	a.emitter = func(name string, data any) {
		switch name {
		case "prompt":
			go a.AnswerPrompt(data.(map[string]any)["id"].(string), PromptAnswer{Accept: true})
		case "ai:screen":
			m := data.(map[string]string)
			go a.AIScreen(m["id"], "R1#show clock\n*10:00:00.000 UTC Mon Dec 8 2026\nR1#")
		}
	}
	port, _ := startFakeDeviceWith(t, "R1", func(s *fakedevice.Server) {
		s.Shell = func(rw io.ReadWriter) {
			r := bufio.NewReader(rw)
			for {
				io.WriteString(rw, "R1#")
				line, err := r.ReadString('\r')
				if err != nil {
					return
				}
				io.WriteString(rw, strings.TrimSpace(line)+"\r\n")
			}
		}
	})
	g, _ := a.SaveNode(store.Node{Name: "Core", IsGroup: true, AIAccess: store.AIRead}, nil)
	hidden, _ := a.SaveNode(store.Node{Name: "Hidden", IsGroup: true}, nil)
	sess := store.Session{Protocol: store.ProtoSSH, Host: "127.0.0.1", Port: port, User: "admin", Auth: store.AuthPassword}
	r1, _ := a.SaveNode(store.Node{Name: "R1", ParentID: g.ID, Session: &sess}, &SecretInput{Password: sp("pw")})
	r2, _ := a.SaveNode(store.Node{Name: "R2", ParentID: hidden.ID, Session: &sess}, &SecretInput{Password: sp("pw")})
	st := a.store.Settings()
	st.AIConnector = true
	_ = a.store.SetSettings(st)
	h := &mcpTools{a: a}
	defer h.unbind()
	call := func(tool string) (string, bool) {
		return h.Call(context.Background(), mcp.Client{Name: "claude-code"}, tool, json.RawMessage(`{}`))
	}
	if out, bad := call("current_session"); !bad || !strings.Contains(out, "not looking at a session") {
		t.Fatalf("no focus: %v %s", bad, out)
	}
	open := func(n *store.Node) string {
		id, err := a.Connect(ConnectRequest{NodeID: n.ID, Cols: 80, Rows: 24})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.waitConnected(t.Context(), id, 10*time.Second); err != nil {
			t.Fatal(err)
		}
		return id
	}
	a.AIFocus(open(r2))
	if out, bad := call("current_session"); !bad || !strings.Contains(out, "R2, which AI assistants may not use") {
		t.Fatalf("hidden: %v %s", bad, out)
	}
	tab1 := open(r1)
	a.AIFocus(tab1)
	out, bad := call("current_session")
	if bad || !strings.Contains(out, "Core/R1") || !strings.Contains(out, "access: read") || !strings.Contains(out, "10:00:00.000 UTC") {
		t.Fatalf("current: %v %s", bad, out)
	}
	if h.tab == nil || h.tab.id != tab1 {
		t.Fatal("not bound to the tab")
	}
	if out, bad := h.Call(context.Background(), mcp.Client{Name: "claude-code"}, "read_output", json.RawMessage(`{}`)); bad || !strings.Contains(out, "show clock") {
		t.Fatalf("read: %v %s", bad, out)
	}
}

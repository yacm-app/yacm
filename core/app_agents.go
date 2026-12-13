// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package core

// AI agents in a terminal tab beside a session: Claude Code, Codex, Gemini
// CLI, GitHub Copilot CLI and Grok Build, installed by the user and signed
// in with their own account. YACM starts the program in a local terminal
// tab, in a folder of its own (ai-agent in the data folder, so the agent's
// "trust this folder" question comes once), with YACM's MCP connector set
// up for it. The agent then works on the session the user looks at
// (current_session) under the same rules as any assistant: the group's AI
// access, approval of other commands, the audit log.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/yacm-app/yacm/internal/localterm"
	"github.com/yacm-app/yacm/internal/store"
)

// aiAgent is an agent program YACM knows how to start.
type aiAgent struct {
	ID      string
	Name    string
	Program string // the command's name on the PATH
	Install string // where to get it
	// args are the program's arguments: dir is the agent folder, exe and
	// mcpArgs the command that starts YACM's MCP server.
	args func(dir, exe string) []string
}

var aiAgents = []aiAgent{
	{ID: "claude", Name: "Claude Code", Program: "claude", Install: "https://code.claude.com/docs/en/setup",
		args: func(dir, exe string) []string {
			return []string{"--mcp-config", filepath.Join(dir, "claude-mcp.json")}
		}},
	{ID: "codex", Name: "Codex", Program: "codex", Install: "https://developers.openai.com/codex/cli",
		args: func(dir, exe string) []string {
			// TOML literal strings: no escaping, no double quotes for cmd.exe.
			return []string{"-c", "mcp_servers.yacm.command='" + exe + "'", "-c", "mcp_servers.yacm.args=['mcp']"}
		}},
	{ID: "gemini", Name: "Gemini CLI", Program: "gemini", Install: "https://geminicli.com",
		args: func(dir, exe string) []string { return nil }}, // .gemini/settings.json in the folder
	{ID: "copilot", Name: "GitHub Copilot CLI", Program: "copilot", Install: "https://docs.github.com/copilot/how-tos/copilot-cli",
		args: func(dir, exe string) []string {
			return []string{"--additional-mcp-config", "@" + filepath.Join(dir, "copilot-mcp.json")}
		}},
	{ID: "grok", Name: "Grok Build", Program: "grok", Install: "https://x.ai/cli",
		args: func(dir, exe string) []string { // .grok/config.toml in the folder
			return []string{"--rules", agentRules}
		}},
}

func agentByID(id string) (aiAgent, bool) {
	for _, g := range aiAgents {
		if g.ID == id {
			return g, true
		}
	}
	return aiAgent{}, false
}

// agentRules are the agent's instructions: AGENTS.md, CLAUDE.md and
// GEMINI.md in its folder, and Grok's --rules (one line, no characters
// cmd.exe treats specially).
const agentRules = "You run inside YACM, a connection manager for network engineers, in a tab beside the session the user works on. " +
	"Work on the network devices only through the YACM tools (MCP server yacm). Start with current_session: it connects you to the session the user looks at. " +
	"Then run_command runs commands there and read_output shows what the tab printed. " +
	"Show commands run at once where the group allows it; YACM asks the user before any other command. " +
	"Never ask for passwords: YACM logs in and masks secrets. Do not use your own shell, SSH or files to reach the devices. " +
	"Before a command that changes a device, say what it does and why, and prefer the smallest change. Answer in the user's language."

// AIAgentInfo is an agent as Settings and the menus show it.
type AIAgentInfo struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Path    string `json:"path"`    // where it was found ("" = not found)
	Custom  string `json:"custom"`  // the path set in Settings
	Install string `json:"install"` // where to get it
}

// AIAgents lists the agents YACM can start and where each was found.
func (a *App) AIAgents() []AIAgentInfo {
	custom := a.store.Settings().AIAgentPaths
	var out []AIAgentInfo
	for _, g := range aiAgents {
		p, _ := findAgent(g, custom[g.ID])
		out = append(out, AIAgentInfo{ID: g.ID, Name: g.Name, Path: p, Custom: custom[g.ID], Install: g.Install})
	}
	return out
}

// agentDirs are where installers put agent programs, for when YACM's PATH
// lacks them (programs started from the desktop on macOS, an install
// after YACM started).
func agentDirs() []string {
	home, _ := os.UserHomeDir()
	if runtime.GOOS == "windows" {
		return []string{filepath.Join(home, ".local", "bin"), filepath.Join(os.Getenv("APPDATA"), "npm"),
			filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "WinGet", "Links"), filepath.Join(home, ".grok", "bin")}
	}
	return []string{filepath.Join(home, ".local", "bin"), filepath.Join(home, ".npm-global", "bin"), filepath.Join(home, ".bun", "bin"),
		filepath.Join(home, ".grok", "bin"), "/opt/homebrew/bin", "/usr/local/bin"}
}

// findAgent finds an agent's program: the path set in Settings, the PATH,
// then the usual install folders.
func findAgent(g aiAgent, custom string) (string, error) {
	if custom != "" {
		if st, err := os.Stat(custom); err != nil || st.IsDir() {
			return "", fmt.Errorf("%s: %s was not found (Settings > Integrations > AI agents)", g.Name, custom)
		}
		return filepath.Abs(custom)
	}
	if p, err := exec.LookPath(g.Program); err == nil {
		return filepath.Abs(p)
	}
	names := []string{g.Program}
	if runtime.GOOS == "windows" {
		names = []string{g.Program + ".exe", g.Program + ".cmd"}
	}
	for _, d := range agentDirs() {
		for _, n := range names {
			p := filepath.Join(d, n)
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				return p, nil
			}
		}
	}
	return "", fmt.Errorf("%s is not installed (%s), or set where it is in Settings > Integrations > AI agents", g.Name, g.Install)
}

// agentFolder writes the agent folder: instructions and YACM's MCP server
// in the form each agent reads.
func (a *App) agentFolder() (string, string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", "", err
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return "", "", err
	}
	if strings.ContainsAny(exe, "'%!^&|<>\"") {
		return "", "", fmt.Errorf("YACM's path %s has characters the agents' configuration cannot take", exe)
	}
	dir := filepath.Join(a.dataDir, "ai-agent")
	server := map[string]any{"command": exe, "args": []string{"mcp"}}
	js := func(v any) []byte { b, _ := json.MarshalIndent(v, "", "  "); return append(b, '\n') }
	md := []byte("# YACM\n\n" + agentRules + "\n")
	files := map[string][]byte{
		"AGENTS.md":        md,
		"CLAUDE.md":        md,
		"GEMINI.md":        md,
		"claude-mcp.json":  js(map[string]any{"mcpServers": map[string]any{"yacm": server}}),
		"copilot-mcp.json": js(map[string]any{"mcpServers": map[string]any{"yacm": map[string]any{"type": "local", "command": exe, "args": []string{"mcp"}, "tools": []string{"*"}}}}),
		filepath.Join(".gemini", "settings.json"): js(map[string]any{"mcpServers": map[string]any{"yacm": server}}),
		filepath.Join(".grok", "config.toml"):     []byte("[mcp_servers.yacm]\ncommand = '" + exe + "'\nargs = ['mcp']\n"),
	}
	for name, b := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return "", "", err
		}
		if err := os.WriteFile(p, b, 0o600); err != nil {
			return "", "", err
		}
	}
	return dir, exe, nil
}

// agentNode is the unsaved local session that runs an agent.
func (a *App) agentNode(id string) (*store.Node, error) {
	g, ok := agentByID(id)
	if !ok {
		return nil, fmt.Errorf("unknown AI agent %q", id)
	}
	path, err := findAgent(g, a.store.Settings().AIAgentPaths[g.ID])
	if err != nil {
		return nil, err
	}
	dir, exe, err := a.agentFolder()
	if err != nil {
		return nil, fmt.Errorf("preparing the agent folder: %w", err)
	}
	lo := &store.LocalOptions{Kind: localterm.KindShell, Shell: path, Dir: dir, Args: g.args(dir, exe)}
	n := &store.Node{ID: "quick-agent-" + store.NewID(), Name: g.Name, Session: &store.Session{Protocol: store.ProtoLocal, Local: lo}}
	if err := store.Validate(n); err != nil {
		return nil, err
	}
	return n, nil
}

// AIAgentCheck tells, before an agent starts beside a tab, whether it is
// installed and whether the session's group lets AI assistants in.
type AIAgentCheck struct {
	Name      string `json:"name"`
	Connector bool   `json:"connector"` // the AI connector is on
	Access    string `json:"access"`    // the session's AI access: none, read, approve; "" = not a session an agent can use
	Session   string `json:"session"`
}

// AIAgentCheck checks agent id for the session in tab besideID ("" = none).
func (a *App) AIAgentCheck(id, besideID string) (AIAgentCheck, error) {
	g, ok := agentByID(id)
	if !ok {
		return AIAgentCheck{}, fmt.Errorf("unknown AI agent %q", id)
	}
	if _, err := findAgent(g, a.store.Settings().AIAgentPaths[g.ID]); err != nil {
		return AIAgentCheck{}, err
	}
	res := AIAgentCheck{Name: g.Name, Connector: a.store.Settings().AIConnector}
	if t, err := a.getTab(besideID); err == nil && t.node != nil {
		res.Session = t.node.Name
		if aiSession(t.node) && !strings.HasPrefix(t.node.ID, "quick-") {
			res.Access = a.store.AIAccess(t.node.ID)
		}
	}
	return res, nil
}

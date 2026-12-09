// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestClaudeDesktopConfig(t *testing.T) {
	a := newTestApp(t)
	pkg, roaming := t.TempDir(), t.TempDir()
	old := claudeDirs
	defer func() { claudeDirs = old }()
	claudeDirs = func() []string { return []string{pkg, roaming} }

	// The packaged app's file has other servers and settings; the other
	// file does not exist yet.
	cfg := filepath.Join(pkg, claudeConfigName)
	before := `{"globalShortcut": "Ctrl+Space", "mcpServers": {"fs": {"command": "npx", "args": ["fs"]}, "yacm": {"command": "old"}}}`
	_ = os.WriteFile(cfg, []byte(before), 0o600)
	st := a.ClaudeDesktopStatus()
	if !st.Found || st.Added || !st.Other || len(st.Files) != 2 {
		t.Fatalf("status before %+v", st)
	}
	st, err := a.AddToClaudeDesktop()
	if err != nil || !st.Added || st.Other {
		t.Fatalf("add: %+v %v", st, err)
	}
	var got struct {
		GlobalShortcut string
		MCPServers     map[string]claudeServer
	}
	b, _ := os.ReadFile(cfg)
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	want := a.yacmServer()
	if got.GlobalShortcut != "Ctrl+Space" || got.MCPServers["fs"].Command != "npx" || got.MCPServers["yacm"].Command != want.Command ||
		strings.Join(got.MCPServers["yacm"].Args, " ") != "mcp" {
		t.Fatalf("written %s", b)
	}
	if bak, _ := os.ReadFile(cfg + ".bak"); string(bak) != before {
		t.Fatalf("backup %q", bak)
	}
	if b, err := os.ReadFile(filepath.Join(roaming, claudeConfigName)); err != nil || !strings.Contains(string(b), `"yacm"`) {
		t.Fatalf("second file: %s %v", b, err)
	}

	// Removing leaves the rest.
	st, err = a.RemoveFromClaudeDesktop()
	if err != nil || st.Added {
		t.Fatalf("remove: %+v %v", st, err)
	}
	b, _ = os.ReadFile(cfg)
	if strings.Contains(string(b), `"yacm"`) || !strings.Contains(string(b), `"fs"`) || !strings.Contains(string(b), "Ctrl+Space") {
		t.Fatalf("after remove %s", b)
	}

	// A file that is not JSON is left alone, and so is the other one.
	_ = os.WriteFile(cfg, []byte("{ broken"), 0o600)
	other, _ := os.ReadFile(filepath.Join(roaming, claudeConfigName))
	if _, err := a.AddToClaudeDesktop(); err == nil || !strings.Contains(err.Error(), "not valid JSON") {
		t.Fatalf("broken: %v", err)
	}
	if b, _ := os.ReadFile(cfg); string(b) != "{ broken" {
		t.Fatal("broken file changed")
	}
	if b, _ := os.ReadFile(filepath.Join(roaming, claudeConfigName)); string(b) != string(other) {
		t.Fatal("other file changed")
	}

	// No Claude Desktop.
	claudeDirs = func() []string { return nil }
	if st := a.ClaudeDesktopStatus(); st.Found || st.Added {
		t.Fatalf("not installed %+v", st)
	}
	if _, err := a.AddToClaudeDesktop(); err == nil {
		t.Fatal("added without Claude Desktop")
	}
}

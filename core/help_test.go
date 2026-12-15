// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package core

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/yacm-app/yacm/internal/mcp"
)

// guideFS holds the documents main.go builds in.
func guideFS(t *testing.T) fstest.MapFS {
	t.Helper()
	fsys := fstest.MapFS{}
	for _, n := range []string{"guide.md", "import-export.md", "security-compliance.md"} {
		b, err := os.ReadFile("../docs/" + n)
		if err != nil {
			t.Fatal(err)
		}
		fsys[n] = &fstest.MapFile{Data: b}
	}
	return fsys
}

// main.go embeds these files; the test keeps the list in step.
func TestHelpDocsEmbedded(t *testing.T) {
	src, err := os.ReadFile("../main.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), "//go:embed docs/guide.md docs/import-export.md docs/security-compliance.md") {
		t.Fatal("main.go does not embed the guide's documents")
	}
}

func TestYACMHelp(t *testing.T) {
	defer setHelpDocs(nil)
	setHelpDocs(nil)
	b := &mcpBridge{dir: t.TempDir()} // no YACM running there
	defer b.close()
	ctx := context.Background()
	if out, bad := b.Call(ctx, mcp.Client{}, "yacm_help", json.RawMessage(`{"question":"jump host"}`)); !bad || !strings.Contains(out, "no user guide") {
		t.Fatalf("without docs: %v %s", bad, out)
	}

	setHelpDocs(guideFS(t))
	found := false
	for _, tool := range b.Tools() {
		found = found || tool.Name == "yacm_help"
	}
	if !found {
		t.Fatal("yacm_help not listed")
	}
	// The bridge answers by itself, without the running YACM.
	out, bad := b.Call(ctx, mcp.Client{}, "yacm_help", json.RawMessage(`{"question":"How do I set up a jump host?"}`))
	if bad || !strings.Contains(out, "> Jump hosts") || !strings.Contains(out, "Ask for a whole section") || len(out) > 2*helpMax {
		t.Fatalf("question: %v %d %s", bad, len(out), out)
	}
	if out, bad := b.Call(ctx, mcp.Client{}, "yacm_help", json.RawMessage(`{"section":"Session logs"}`)); bad || !strings.HasPrefix(out, "# YACM user guide > Session logs") {
		t.Fatalf("section: %v %s", bad, out)
	}
	if out, bad := b.Call(ctx, mcp.Client{}, "yacm_help", nil); bad || !strings.Contains(out, "- YACM user guide: Getting started;") {
		t.Fatalf("contents: %v %s", bad, out)
	}
	if out, bad := b.Call(ctx, mcp.Client{}, "yacm_help", json.RawMessage(`{"question":1}`)); !bad || !strings.Contains(out, "invalid arguments") {
		t.Fatalf("bad arguments: %v %s", bad, out)
	}

	// Over MCP: tools, and the documents as resources.
	var w bytes.Buffer
	in := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"c","version":"1"}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"resources/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"resources/read","params":{"uri":"yacm://docs/import-export"}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"yacm_help","arguments":{"question":"import from SecureCRT"}}}`,
	}, "\n") + "\n"
	if err := mcp.Serve(ctx, strings.NewReader(in), &w, mcp.Info{Name: "YACM", Version: appVersion, Instructions: mcpInstructions}, b); err != nil {
		t.Fatal(err)
	}
	out = w.String()
	for _, want := range []string{`"resources":{}`, `"uri":"yacm://docs/guide"`, `"mimeType":"text/markdown"`, `# Importing and exporting`, `SecureCRT`, `call yacm_help`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s in %s", want, out[:min(len(out), 3000)])
		}
	}

	// In the running YACM it works with the connector off, too.
	a := newTestApp(t)
	h := &mcpTools{a: a}
	if out, bad := h.Call(ctx, mcp.Client{}, "yacm_help", json.RawMessage(`{"question":"Windows Hello"}`)); bad || !strings.Contains(out, "Hello") {
		t.Fatalf("app: %v %s", bad, out)
	}
	if _, bad := h.Call(ctx, mcp.Client{}, "list_sessions", nil); !bad {
		t.Fatal("other tools work with the connector off")
	}
}

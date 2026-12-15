// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
)

type echo struct{ last Client }

func (e *echo) Tools() []Tool {
	return []Tool{{Name: "echo", Description: "Says it back", InputSchema: json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}}}`)}}
}

func (e *echo) Call(_ context.Context, c Client, name string, args json.RawMessage) (string, bool) {
	e.last = c
	var a struct{ Text string }
	_ = json.Unmarshal(args, &a)
	return "you said " + a.Text, a.Text == "bad"
}

func run(t *testing.T, h Handler, lines ...string) []map[string]any {
	t.Helper()
	var out bytes.Buffer
	if err := Serve(context.Background(), strings.NewReader(strings.Join(lines, "\n")+"\n"), &out, Info{Name: "YACM", Version: "1.3.0"}, h); err != nil {
		t.Fatal(err)
	}
	var res []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if l == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("%q: %v", l, err)
		}
		res = append(res, m)
	}
	return res
}

func TestLegacyHandshake(t *testing.T) {
	h := &echo{}
	res := run(t, h,
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":2,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"claude-ai","version":"0.1"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"echo","arguments":{"text":"hi"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"nope"}}`,
		`{"jsonrpc":"2.0","id":6,"method":"ping"}`,
		`not json`,
	)
	if len(res) != 7 {
		t.Fatalf("%d answers: %v", len(res), res)
	}
	if res[0]["error"] == nil {
		t.Error("tools/list before initialize was answered")
	}
	init := res[1]["result"].(map[string]any)
	if init["protocolVersion"] != "2025-06-18" || init["serverInfo"].(map[string]any)["name"] != "YACM" {
		t.Errorf("initialize %v", init)
	}
	tools := res[2]["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 1 || res[2]["result"].(map[string]any)["resultType"] != nil {
		t.Errorf("tools %v", res[2])
	}
	call := res[3]["result"].(map[string]any)
	if call["content"].([]any)[0].(map[string]any)["text"] != "you said hi" || call["isError"] != false {
		t.Errorf("call %v", call)
	}
	if h.last.Name != "claude-ai" {
		t.Errorf("client %v", h.last)
	}
	if res[4]["error"].(map[string]any)["code"].(float64) != codeParams {
		t.Errorf("unknown tool %v", res[4])
	}
	if res[6]["error"].(map[string]any)["code"].(float64) != codeParse {
		t.Errorf("parse %v", res[6])
	}
	// An unknown version gets the newest legacy one.
	res = run(t, h, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2099-01-01"}}`)
	if res[0]["result"].(map[string]any)["protocolVersion"] != LegacyVersions[0] {
		t.Errorf("version %v", res[0])
	}
}

func TestModern(t *testing.T) {
	h := &echo{}
	meta := `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientInfo":{"name":"modern","version":"2"},"io.modelcontextprotocol/clientCapabilities":{}}`
	res := run(t, h,
		`{"jsonrpc":"2.0","id":"d","method":"server/discover","params":{`+meta+`}}`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{`+meta+`,"name":"echo","arguments":{"text":"bad"}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"1900-01-01"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/list","params":{`+meta+`}}`,
	)
	d := res[0]["result"].(map[string]any)
	if d["resultType"] != "complete" || d["supportedVersions"].([]any)[0] != "2026-07-28" {
		t.Errorf("discover %v", d)
	}
	// Caching hints are required on discover and list results (Codex
	// refuses a discover result without them).
	l := res[3]["result"].(map[string]any)
	for _, r := range []map[string]any{d, l} {
		if r["ttlMs"] != float64(0) || r["cacheScope"] != "private" {
			t.Errorf("caching hints %v", r)
		}
	}
	c := res[1]["result"].(map[string]any)
	if c["resultType"] != "complete" || c["isError"] != true || h.last.Name != "modern" {
		t.Errorf("call %v %v", c, h.last)
	}
	e := res[2]["error"].(map[string]any)
	if e["code"].(float64) != codeUnsupported || e["data"].(map[string]any)["requested"] != "1900-01-01" {
		t.Errorf("version error %v", e)
	}
}

type docs struct{ echo }

func (docs) Resources() []Resource {
	return []Resource{{URI: "yacm://docs/guide", Name: "guide", MimeType: "text/markdown"}}
}

func (docs) ReadResource(uri string) (string, bool) {
	return "# Guide", uri == "yacm://docs/guide"
}

func TestResources(t *testing.T) {
	// A handler without documents offers none.
	res := run(t, &echo{},
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"c","version":"1"}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"resources/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"resources/read","params":{"uri":"yacm://docs/guide"}}`,
	)
	if caps := res[0]["result"].(map[string]any)["capabilities"].(map[string]any); caps["resources"] != nil {
		t.Errorf("capabilities %v", caps)
	}
	if l := res[1]["result"].(map[string]any)["resources"].([]any); len(l) != 0 {
		t.Errorf("list %v", l)
	}
	if e := res[2]["error"].(map[string]any); e["code"].(float64) != codeNotFound {
		t.Errorf("read %v", e)
	}

	meta := `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientInfo":{"name":"modern","version":"2"},"io.modelcontextprotocol/clientCapabilities":{}}`
	res = run(t, &docs{},
		`{"jsonrpc":"2.0","id":"d","method":"server/discover","params":{`+meta+`}}`,
		`{"jsonrpc":"2.0","id":1,"method":"resources/list","params":{`+meta+`}}`,
		`{"jsonrpc":"2.0","id":2,"method":"resources/read","params":{`+meta+`,"uri":"yacm://docs/guide"}}`,
		`{"jsonrpc":"2.0","id":3,"method":"resources/read","params":{`+meta+`,"uri":"yacm://docs/none"}}`,
		`{"jsonrpc":"2.0","id":4,"method":"resources/templates/list","params":{`+meta+`}}`,
	)
	if caps := res[0]["result"].(map[string]any)["capabilities"].(map[string]any); caps["resources"] == nil {
		t.Errorf("capabilities %v", caps)
	}
	l := res[1]["result"].(map[string]any)
	if r := l["resources"].([]any); len(r) != 1 || r[0].(map[string]any)["uri"] != "yacm://docs/guide" || l["cacheScope"] != "private" {
		t.Errorf("list %v", l)
	}
	c := res[2]["result"].(map[string]any)["contents"].([]any)[0].(map[string]any)
	if c["text"] != "# Guide" || c["mimeType"] != "text/markdown" {
		t.Errorf("read %v", c)
	}
	if e := res[3]["error"].(map[string]any); e["code"].(float64) != codeNotFound {
		t.Errorf("missing %v", e)
	}
	if tl := res[4]["result"].(map[string]any); tl["resourceTemplates"] == nil || tl["ttlMs"] != float64(0) {
		t.Errorf("templates %v", tl)
	}
}

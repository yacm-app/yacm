// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package aichat

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

var tools = []Tool{{Name: "run_command", Description: "Runs a command", Schema: json.RawMessage(`{"type":"object","properties":{"command":{"type":"string"}}}`)}}

// history: the user asked, the model ran a command, YACM answered.
var history = []Message{
	{Role: "user", Content: []Block{{Type: "text", Text: "Why is Gi1/0/1 down?"}}},
	{Role: "assistant", Content: []Block{{Type: "text", Text: "Let me look."}, {Type: "tool_use", ID: "t1", Name: "run_command", Input: json.RawMessage(`{"command":"show int gi1/0/1"}`)}}},
	{Role: "user", Content: []Block{{Type: "tool_result", ID: "t1", Text: "Gi1/0/1 is down, line protocol is down (err-disabled)"}}},
}

func TestAnthropic(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" || r.Header.Get("x-api-key") != "sk-ant" || r.Header.Get("anthropic-version") == "" {
			http.Error(w, `{"error":{"message":"bad"}}`, 401)
			return
		}
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &got)
		w.Header().Set("Content-Type", "text/event-stream")
		for _, e := range []string{
			`{"type":"message_start","message":{}}`,
			`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"It is "}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"err-disabled."}}`,
			`{"type":"content_block_stop","index":0}`,
			`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"t2","name":"run_command","input":{}}}`,
			`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"command\": \"show err"}}`,
			`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"disable recovery\"}"}}`,
			`{"type":"content_block_stop","index":1}`,
			`{"type":"message_delta","delta":{"stop_reason":"tool_use"}}`,
			`{"type":"message_stop"}`,
		} {
			var ev struct{ Type string }
			_ = json.Unmarshal([]byte(e), &ev)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, e)
		}
	}))
	defer srv.Close()
	c, _ := New(Config{Kind: Anthropic, URL: srv.URL + "/v1/", Key: "sk-ant"}, nil)
	var streamed strings.Builder
	m, stop, err := c.Send(context.Background(), Request{Model: "claude-x", System: "Be brief.", Messages: history, Tools: tools}, func(s string) { streamed.WriteString(s) })
	if err != nil {
		t.Fatal(err)
	}
	if stop != "tool_use" || streamed.String() != "It is err-disabled." || len(m.Content) != 2 || m.Content[1].Name != "run_command" ||
		string(m.Content[1].Input) != `{"command": "show errdisable recovery"}` || m.Content[1].ID != "t2" {
		t.Fatalf("answer %+v stop %q", m, stop)
	}
	// What was sent: the system prompt, tools, and the tool result.
	msgs := got["messages"].([]any)
	last := msgs[2].(map[string]any)["content"].([]any)[0].(map[string]any)
	if got["system"] != "Be brief." || got["stream"] != true || last["type"] != "tool_result" || last["tool_use_id"] != "t1" || len(got["tools"].([]any)) != 1 {
		t.Fatalf("request %v", got)
	}
	// A wrong key.
	bad, _ := New(Config{Kind: Anthropic, URL: srv.URL + "/v1", Key: "nope"}, nil)
	if _, _, err := bad.Send(context.Background(), Request{Model: "m", Messages: history[:1]}, func(string) {}); err == nil || !strings.Contains(err.Error(), "refused the API key") {
		t.Fatalf("bad key: %v", err)
	}
}

func TestOpenAICompatible(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-oa" {
			http.Error(w, `{"error":{"message":"no key"}}`, 401)
			return
		}
		if r.URL.Path == "/v1/models" {
			fmt.Fprint(w, `{"data":[{"id":"model-b"},{"id":"model-a"}]}`)
			return
		}
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &got)
		for _, e := range []string{
			`{"choices":[{"delta":{"content":"Checking "}}]}`,
			`{"choices":[{"delta":{"content":"the port.","tool_calls":[{"index":0,"id":"c1","function":{"name":"run_command","arguments":"{\"comm"}}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"and\":\"show log\"}"}}]}}]}`,
			`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
			`[DONE]`,
		} {
			fmt.Fprintf(w, "data: %s\n\n", e)
		}
	}))
	defer srv.Close()
	c, err := New(Config{Kind: Compatible, URL: srv.URL + "/v1", Key: "sk-oa"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	models, err := c.Models(context.Background())
	if err != nil || strings.Join(models, ",") != "model-a,model-b" {
		t.Fatalf("models %v %v", models, err)
	}
	var streamed strings.Builder
	m, stop, err := c.Send(context.Background(), Request{Model: "model-a", System: "Be brief.", Messages: history, Tools: tools}, func(s string) { streamed.WriteString(s) })
	if err != nil {
		t.Fatal(err)
	}
	if stop != "tool_use" || streamed.String() != "Checking the port." || len(m.Content) != 2 || string(m.Content[1].Input) != `{"command":"show log"}` {
		t.Fatalf("answer %+v %q", m, stop)
	}
	msgs := got["messages"].([]any)
	roles := []string{}
	for _, x := range msgs {
		roles = append(roles, x.(map[string]any)["role"].(string))
	}
	// system, user, assistant (text and the call), tool
	if strings.Join(roles, ",") != "system,user,assistant,tool" {
		t.Fatalf("roles %v", roles)
	}
	asst := msgs[2].(map[string]any)
	tool := msgs[3].(map[string]any)
	if asst["tool_calls"].([]any)[0].(map[string]any)["id"] != "t1" || tool["tool_call_id"] != "t1" {
		t.Fatalf("messages %v", msgs)
	}
	if _, err := New(Config{Kind: Compatible}, nil); err == nil {
		t.Fatal("compatible without a URL")
	}
}

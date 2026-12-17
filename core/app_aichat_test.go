// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package core

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yacm-app/yacm/internal/fakedevice"
	"github.com/yacm-app/yacm/internal/store"
)

// The chat beside a tab: the model reads the screen, runs a show command at
// once (the folder lets AI read), asks before a configuration command, and
// never sees a password.
func TestAIChat(t *testing.T) {
	a := newTestApp(t)
	var mu sync.Mutex
	var events []map[string]any
	approved := make(chan string, 4)
	a.emitter = func(name string, data any) {
		if name == "prompt" { // the host key
			go a.AnswerPrompt(data.(map[string]any)["id"].(string), PromptAnswer{Accept: true})
		}
		if name != "aichat" {
			return
		}
		ev := data.(map[string]any)
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
		if ev["kind"] == "approve" {
			approved <- ev["callId"].(string)
		}
	}
	port, _ := startFakeDeviceWith(t, "R1", func(s *fakedevice.Server) {
		s.Shell = func(rw io.ReadWriter) {
			r := bufio.NewReader(rw)
			mode := "#"
			for {
				io.WriteString(rw, "R1"+mode)
				line, err := r.ReadString('\r')
				if err != nil {
					return
				}
				cmd := strings.TrimSpace(line)
				io.WriteString(rw, cmd+"\r\n")
				switch cmd {
				case "show run | inc secret":
					io.WriteString(rw, "enable secret 9 $9$abcdefghijklmnop\r\nusername admin password 0 hunter2\r\n")
				case "conf t":
					mode = "(config)#"
				}
			}
		}
	})
	g, _ := a.SaveNode(store.Node{Name: "Core", IsGroup: true, AIAccess: store.AIApprove}, nil)
	sess := store.Session{Protocol: store.ProtoSSH, Host: "127.0.0.1", Port: port, User: "admin", Auth: store.AuthPassword}
	r1, err := a.SaveNode(store.Node{Name: "R1", ParentID: g.ID, Session: &sess}, &SecretInput{Password: sp("pw")})
	if err != nil {
		t.Fatal(err)
	}

	// The provider: four answers, then the requests it got.
	var reqs []string
	answers := []string{
		`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"t1","name":"read_output"}}
{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{}"}}
{"type":"message_delta","delta":{"stop_reason":"tool_use"}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"t2","name":"run_command"}}
{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"command\":\"show run | inc secret\"}"}}
{"type":"message_delta","delta":{"stop_reason":"tool_use"}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"t3","name":"run_command"}}
{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"command\":\"conf t\"}"}}
{"type":"message_delta","delta":{"stop_reason":"tool_use"}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}
{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Done."}}
{"type":"message_delta","delta":{"stop_reason":"end_turn"}}`,
		// Show commands only: conf t is not run.
		`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"t5","name":"run_command"}}
{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"command\":\"conf t\"}"}}
{"type":"message_delta","delta":{"stop_reason":"tool_use"}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}
{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Run conf t yourself."}}
{"type":"message_delta","delta":{"stop_reason":"end_turn"}}`,
		// Nothing: not even a show command.
		`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"t7","name":"run_command"}}
{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"command\":\"show clock\"}"}}
{"type":"message_delta","delta":{"stop_reason":"tool_use"}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}
{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Run show clock yourself."}}
{"type":"message_delta","delta":{"stop_reason":"end_turn"}}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != "sk-test" {
			http.Error(w, "{}", 401)
			return
		}
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		reqs = append(reqs, string(b))
		n := len(reqs) - 1
		mu.Unlock()
		for _, e := range strings.Split(answers[min(n, len(answers)-1)], "\n") {
			fmt.Fprintf(w, "data: %s\n\n", e)
		}
		fmt.Fprint(w, "data: {\"type\":\"message_stop\"}\n\n")
	}))
	defer srv.Close()

	if info := a.AIChatInfo(); info.Ready {
		t.Fatal("ready before it was set up")
	}
	if err := a.AIChatSaveKey("p1", "sk-test"); err != nil {
		t.Fatal(err)
	}
	st := a.store.Settings()
	st.AIProviders = []store.AIProvider{
		{ID: "p0", Kind: "openai", Models: []string{"gpt-test"}}, // no key: not used
		{ID: "p1", Kind: "anthropic", Name: "Claude", URL: srv.URL + "/v1", Models: []string{"claude-test"}},
	}
	_ = a.store.SetSettings(st)
	if info := a.AIChatInfo(); !info.Ready || info.Provider != "p1" || info.Model != "claude-test" || len(info.Providers) != 2 || info.Keys["p0"] || !info.Keys["p1"] {
		t.Fatalf("info %+v", info)
	}

	tabID, err := a.Connect(ConnectRequest{NodeID: r1.ID, Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.waitConnected(t.Context(), tabID, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	if err := a.AIChatOpen(tabID, "R1#show clock\n*10:00:00.000 UTC Mon Dec 8 2026\nR1#"); err != nil {
		t.Fatal(err)
	}
	if err := a.AIChatSend(tabID, "Check the secrets", "p1", "claude-test"); err != nil {
		t.Fatal(err)
	}
	select {
	case id := <-approved:
		if id != "t3" {
			t.Fatalf("approval for %s", id)
		}
		a.AIChatApprove(tabID, id, true)
	case <-time.After(20 * time.Second):
		t.Fatal("no approval asked")
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		mu.Lock()
		done := len(events) > 0 && events[len(events)-1]["kind"] == "done"
		mu.Unlock()
		if done || time.Now().After(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	mu.Lock()
	if len(reqs) != 4 {
		t.Fatalf("%d requests", len(reqs))
	}
	all := strings.Join(reqs, "\n")
	// The screen went in, the output too, masked; the session's password
	// never did.
	if !strings.Contains(all, "10:00:00.000 UTC") || !strings.Contains(all, "username admin password") ||
		strings.Contains(all, "hunter2") || strings.Contains(all, "$9$abcdefghijklmnop") || strings.Contains(all, `"pw"`) {
		t.Fatalf("requests: %s", all)
	}
	if !strings.Contains(reqs[0], `"system":"You are the AI assistant inside YACM`) || !strings.Contains(reqs[0], "Core") {
		t.Fatalf("system prompt: %s", reqs[0])
	}
	if !strings.Contains(reqs[0], `"name":"yacm_help"`) || !strings.Contains(reqs[0], "call yacm_help") {
		t.Fatalf("yacm_help not offered: %s", reqs[0])
	}
	var kinds []string
	for _, e := range events {
		k := e["kind"].(string)
		if k == "tool" {
			k += ":" + e["status"].(string)
		}
		kinds = append(kinds, k)
	}
	got := strings.Join(kinds, ",")
	want := "tool:done,tool:running,tool:done,approve,tool:running,tool:done,text,done"
	if got != want {
		t.Fatalf("events %s, want %s", got, want)
	}
	b, _ := os.ReadFile(filepath.Join(a.mcpDir(), mcpAudit))
	if !strings.Contains(string(b), `"command":"conf t","decision":"approved"`) || !strings.Contains(string(b), "YACM chat (Claude claude-test)") {
		t.Fatalf("audit: %s", b)
	}
	var rec map[string]any
	if json.Unmarshal([]byte(strings.Split(strings.TrimSpace(string(b)), "\n")[0]), &rec) != nil {
		t.Fatal("audit not JSON")
	}

	mu.Unlock()

	// The setting means what it says, as for agents: with show commands
	// only, conf t is not run (and not offered to approve); with nothing,
	// not even show clock. The AI is told why, the chat shows where to
	// change it.
	round := func(access string, msg, cmd string) {
		t.Helper()
		g.AIAccess = access
		if _, err := a.SaveNode(*g, nil); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		events = nil
		mu.Unlock()
		if err := a.AIChatSend(tabID, msg, "p1", "claude-test"); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(20 * time.Second)
		for {
			mu.Lock()
			done := len(events) > 0 && events[len(events)-1]["kind"] == "done"
			mu.Unlock()
			if done || time.Now().After(deadline) {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		mu.Lock()
		defer mu.Unlock()
		var refused map[string]any
		for _, e := range events {
			if e["kind"] == "approve" {
				t.Fatalf("%s: approval asked for %v", access, e["commands"])
			}
			if e["kind"] == "tool" && e["status"] == "refused" {
				refused = e
			}
		}
		if refused == nil || refused["access"] != access || refused["nodeId"] != r1.ID {
			t.Fatalf("%s: events %v", access, events)
		}
		b, _ := os.ReadFile(filepath.Join(a.mcpDir(), mcpAudit))
		if !strings.Contains(string(b), `"command":"`+cmd+`","decision":"refused"`) {
			t.Fatalf("%s: audit %s", access, b)
		}
		last := reqs[len(reqs)-1]
		if !strings.Contains(last, "Not run") || !strings.Contains(last, "code block") {
			t.Fatalf("%s: the AI was not told: %s", access, last)
		}
	}
	round(store.AIRead, "Configure it", "conf t")
	if !strings.Contains(reqs[len(reqs)-1], "may not run here") {
		t.Fatalf("system prompt for show commands only: %s", reqs[len(reqs)-1])
	}
	round(store.AINone, "What time is it there?", "show clock")
	if !strings.Contains(reqs[len(reqs)-1], "You may not run commands in this tab") {
		t.Fatalf("system prompt for nothing: %s", reqs[len(reqs)-1])
	}
}

// Insert sends a code block line by line: the pager after the first command
// is answered (pasted at once, it would take the "s" of the next line), and
// a question from the device stops it.
func TestAIChatInsert(t *testing.T) {
	a := newTestApp(t)
	a.emitter = func(name string, data any) {
		if name == "prompt" {
			go a.AnswerPrompt(data.(map[string]any)["id"].(string), PromptAnswer{Accept: true})
		}
	}
	var mu sync.Mutex
	var got []string
	port, _ := startFakeDeviceWith(t, "R1", func(s *fakedevice.Server) {
		s.Shell = func(rw io.ReadWriter) {
			r := bufio.NewReader(rw)
			for {
				io.WriteString(rw, "R1#")
				line, err := r.ReadString('\r')
				if err != nil {
					return
				}
				cmd := strings.TrimSpace(line)
				mu.Lock()
				got = append(got, cmd)
				mu.Unlock()
				io.WriteString(rw, cmd+"\r\n")
				switch cmd {
				case "show interfaces status":
					for i := 1; i <= 30; i++ {
						fmt.Fprintf(rw, "Gi1/0/%d connected\r\n", i)
						if i == 20 {
							io.WriteString(rw, " --More-- ")
							if _, err := r.ReadByte(); err != nil { // any key goes on, as on IOS
								return
							}
							io.WriteString(rw, "\r          \r")
						}
					}
				case "copy running-config startup-config":
					io.WriteString(rw, "Destination filename [startup-config]? ")
					if _, err := r.ReadString('\r'); err != nil {
						return
					}
					io.WriteString(rw, "\r\n[OK]\r\n")
				}
			}
		}
	})
	sess := store.Session{Protocol: store.ProtoSSH, Host: "127.0.0.1", Port: port, User: "admin", Auth: store.AuthPassword}
	r1, err := a.SaveNode(store.Node{Name: "R1", Session: &sess}, &SecretInput{Password: sp("pw")})
	if err != nil {
		t.Fatal(err)
	}
	tabID, err := a.Connect(ConnectRequest{NodeID: r1.ID, Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.waitConnected(t.Context(), tabID, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	res, err := a.AIChatInsert(tabID, "show interfaces status\nshow interfaces counters errors\n\ncopy running-config startup-config\nshow clock\n")
	if err != nil {
		t.Fatal(err)
	}
	if res != (AIInsert{Sent: 3, Left: 1, Question: "Destination filename [startup-config]?"}) {
		t.Fatalf("result %+v", res)
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(got, "|") != "show interfaces status|show interfaces counters errors|copy running-config startup-config" {
		t.Fatalf("the device got %q", got)
	}
}

// Providers: a test build's single provider is still found with its key,
// and saving the settings forgets the keys of providers taken out.
func TestAIProviders(t *testing.T) {
	a := newTestApp(t)
	if err := a.AIChatSaveKey("openai", "sk-old"); err != nil {
		t.Fatal(err)
	}
	st := a.store.Settings()
	st.AIChatProvider, st.AIChatModel = "openai", "chat-latest"
	if err := a.SaveSettings(st); err != nil {
		t.Fatal(err)
	}
	info := a.AIChatInfo()
	if !info.Ready || info.Provider != "openai" || info.Model != "chat-latest" || len(info.Providers) != 1 || !info.Keys["openai"] || info.Providers[0].Kind != "openai" {
		t.Fatalf("info %+v", info)
	}
	if err := a.AIChatSaveKey("p2", "sk-new"); err != nil {
		t.Fatal(err)
	}
	st.AIProviders = []store.AIProvider{{ID: "p2", Kind: "anthropic", Models: []string{"claude-a", "claude-b"}}}
	st.AIChatProvider, st.AIChatModel = "p2", "claude-b"
	if err := a.SaveSettings(st); err != nil {
		t.Fatal(err)
	}
	if a.vault.Has(aiKeyPrefix+"openai") || !a.vault.Has(aiKeyPrefix+"p2") {
		t.Fatal("keys not tidied")
	}
	if p, m, ok := a.aiChoice("p2", "claude-a"); !ok || p.ID != "p2" || m != "claude-a" {
		t.Fatalf("choice %v %s %v", p, m, ok)
	}
	if p, m, ok := a.aiChoice("gone", "x"); !ok || p.ID != "p2" || m != "claude-b" {
		t.Fatalf("fallback %v %s %v", p, m, ok)
	}
	if err := a.AIChatSaveKey("../x", "k"); err == nil {
		t.Fatal("a provider ID with a slash")
	}
}

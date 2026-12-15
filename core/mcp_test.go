// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package core

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yacm-app/yacm/internal/fakedevice"
	"github.com/yacm-app/yacm/internal/mcp"
	"github.com/yacm-app/yacm/internal/store"
)

func TestReadOnlyCommands(t *testing.T) {
	for _, c := range []string{"show version", "sh ip int br | inc up", "display current-configuration | include sysname", "show run | section bgp", "ping 10.0.0.1", "terminal length 0", "show interfaces | json", "ip route"} {
		if !readOnly(c) {
			t.Errorf("%q is read-only", c)
		}
	}
	for _, c := range []string{"conf t", "reload", "show run ; reload", "show run | tee flash:x", "show run > flash:x", "show `reload`", "copy run start", "write memory", "show run | append flash:x", "showx", "show $(reboot)", "debug all", "clear counters", "show run || reload"} {
		if readOnly(c) {
			t.Errorf("%q is not read-only", c)
		}
	}
}

// An assistant lists the sessions, opens one, runs show commands through a
// pager, is refused a configuration command in a read-only folder and gets
// it after approval in an "approve" one.
func TestAIConnectorSession(t *testing.T) {
	a := newTestApp(t)
	var mu sync.Mutex
	approve := true
	var prompts []map[string]any
	var sent []string
	a.emitter = func(name string, data any) {
		switch name {
		case "prompt":
			p := data.(map[string]any)
			mu.Lock()
			if p["kind"] == "aiapprove" {
				prompts = append(prompts, p)
			}
			ok := approve || p["kind"] != "aiapprove"
			mu.Unlock()
			go a.AnswerPrompt(p["id"].(string), PromptAnswer{Accept: ok})
		case "ai:open":
			m := data.(map[string]string)
			go func() {
				id, err := a.Connect(ConnectRequest{NodeID: m["nodeId"], Cols: 80, Rows: 24})
				if err != nil {
					id = ""
				}
				a.AIOpened(m["id"], id)
			}()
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
				mu.Lock()
				sent = append(sent, cmd)
				mu.Unlock()
				io.WriteString(rw, cmd+"\r\n")
				switch cmd {
				case "show version":
					for i := 1; i <= 30; i++ {
						fmt.Fprintf(rw, "line %d\r\n", i)
						if i == 20 {
							io.WriteString(rw, " --More-- ")
							if b, err := r.ReadByte(); err != nil || b != ' ' {
								return
							}
							io.WriteString(rw, "\b\b\b\b\b\b\b\b\b\b          \b\b\b\b\b\b\b\b\b\b")
						}
					}
				case "show run | inc secret":
					io.WriteString(rw, "enable secret 9 $9$abcdefghijklmnop\r\nusername admin password 0 hunter2\r\n")
				case "conf t":
					mode = "(config)#"
				case "end":
					mode = "#"
				}
			}
		}
	})
	ro, err := a.SaveNode(store.Node{Name: "Core", IsGroup: true, AIAccess: store.AIRead}, nil)
	if err != nil {
		t.Fatal(err)
	}
	hidden, _ := a.SaveNode(store.Node{Name: "Hidden", IsGroup: true}, nil)
	sess := store.Session{Protocol: store.ProtoSSH, Host: "127.0.0.1", Port: port, User: "admin", Auth: store.AuthPassword}
	r1, err := a.SaveNode(store.Node{Name: "R1", ParentID: ro.ID, Session: &sess}, &SecretInput{Password: sp("pw")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.SaveNode(store.Node{Name: "R2", ParentID: hidden.ID, Session: &sess}, &SecretInput{Password: sp("pw")}); err != nil {
		t.Fatal(err)
	}

	h := &mcpTools{a: a}
	defer h.unbind()
	call := func(tool, args string) (string, bool) {
		t.Helper()
		return h.Call(context.Background(), mcp.Client{Name: "test-ai"}, tool, json.RawMessage(args))
	}
	if out, bad := call("list_sessions", `{}`); !bad || !strings.Contains(out, "off") {
		t.Fatalf("connector off: %v %s", bad, out)
	}
	st := a.store.Settings()
	st.AIConnector = true
	if err := a.store.SetSettings(st); err != nil {
		t.Fatal(err)
	}
	out, _ := call("list_sessions", `{}`)
	if !strings.Contains(out, `"Core/R1"`) || strings.Contains(out, "R2") || strings.Contains(out, "pw") {
		t.Fatalf("list: %s", out)
	}
	if out, bad := call("open_session", `{"session":"R2"}`); !bad {
		t.Fatalf("opened a hidden session: %s", out)
	}
	if out, bad := call("open_session", `{"session":"core/r1"}`); bad || !strings.Contains(out, "R1#") {
		t.Fatalf("open: %v %s", bad, out)
	}
	out, bad := call("run_command", `{"command":"show version"}`)
	if bad || !strings.Contains(out, "line 1\n") || !strings.Contains(out, "line 30\n") || strings.Contains(out, "More") || !strings.HasSuffix(out, "R1#") {
		t.Fatalf("show version: %v\n%s", bad, out)
	}
	// While another assistant (or the chat) runs a command in the tab, this
	// one waits its turn.
	h.tab.aiRun.Lock()
	done := make(chan string)
	go func() { o, _ := call("run_command", `{"command":"show clock"}`); done <- o }()
	time.Sleep(300 * time.Millisecond)
	mu.Lock()
	early := slices.Contains(sent, "show clock")
	mu.Unlock()
	h.tab.aiRun.Unlock()
	if early {
		t.Fatal("a command ran while another held the tab")
	}
	if o := <-done; !strings.Contains(o, "show clock") {
		t.Fatalf("after its turn: %s", o)
	}
	out, _ = call("run_command", `{"command":"show run | inc secret"}`)
	if strings.Contains(out, "hunter2") || strings.Contains(out, "abcdefghijklmnop") {
		t.Fatalf("secrets not masked:\n%s", out)
	}
	if out, bad := call("run_command", `{"command":"conf t\nhostname X\nend"}`); !bad || !strings.Contains(out, "read-only") {
		t.Fatalf("conf t in a read-only folder: %v %s", bad, out)
	}
	mu.Lock()
	if len(prompts) != 0 || strings.Contains(strings.Join(sent, ","), "conf t") {
		t.Fatalf("prompts %v sent %v", prompts, sent)
	}
	mu.Unlock()

	// With approval.
	g, _ := a.store.Get(ro.ID)
	g.AIAccess = store.AIApprove
	if _, err := a.SaveNode(*g, nil); err != nil {
		t.Fatal(err)
	}
	if _, bad := call("open_session", `{"session":"`+r1.ID+`"}`); bad {
		t.Fatal("reopen")
	}
	if out, bad := call("run_command", `{"command":"conf t\nhostname X\nend"}`); bad || !strings.Contains(out, "R1(config)#") {
		t.Fatalf("approved: %v %s", bad, out)
	}
	mu.Lock()
	if len(prompts) != 1 || prompts[0]["kind"] != "aiapprove" || prompts[0]["client"] != "test-ai" {
		t.Fatalf("prompts %v", prompts)
	}
	approve = false
	mu.Unlock()
	if out, bad := call("run_command", `{"command":"reload"}`); !bad || !strings.Contains(out, "did not approve") {
		t.Fatalf("denied: %v %s", bad, out)
	}
	mu.Lock()
	if strings.Contains(strings.Join(sent, ","), "reload") {
		t.Fatal("reload was sent")
	}
	mu.Unlock()
	if out, _ := call("read_output", `{"lines":3}`); !strings.Contains(out, "R1#") {
		t.Fatalf("read: %s", out)
	}
	call("close_session", `{}`)

	b, err := os.ReadFile(filepath.Join(a.mcpDir(), mcpAudit))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"decision":"refused"`, `"decision":"approved"`, `"decision":"denied"`, `"client":"test-ai"`, `"command":"show version"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("audit log lacks %s:\n%s", want, b)
		}
	}
}

// The bridge reaches the running YACM over the socket with the token.
func TestAIConnectorBridge(t *testing.T) {
	a := newTestApp(t)
	a.loc.Default = t.TempDir() // short path for the socket
	b := &mcpBridge{dir: a.loc.Default}
	defer b.close()
	if out, bad := b.Call(context.Background(), mcp.Client{}, "list_sessions", nil); !bad || !strings.Contains(out, "not running") {
		t.Fatalf("before: %s", out)
	}
	st := a.store.Settings()
	st.AIConnector = true
	if err := a.SaveSettings(st); err != nil {
		t.Fatal(err)
	}
	if out, bad := b.Call(context.Background(), mcp.Client{Name: "x"}, "list_sessions", nil); bad || !strings.Contains(out, "No sessions") {
		t.Fatalf("after: %v %s", bad, out)
	}
	// A wrong token gets nothing.
	if err := os.WriteFile(filepath.Join(a.loc.Default, mcpToken), []byte("nope\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	b2 := &mcpBridge{dir: a.loc.Default}
	defer b2.close()
	if _, bad := b2.Call(context.Background(), mcp.Client{}, "list_sessions", nil); !bad {
		t.Fatal("a wrong token was let in")
	}
	st.AIConnector = false
	if err := a.SaveSettings(st); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(a.loc.Default, mcpSocket)); !os.IsNotExist(err) {
		t.Fatal("the socket stayed")
	}
}

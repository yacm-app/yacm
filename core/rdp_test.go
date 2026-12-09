// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package core

import (
	"bufio"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf16"

	"golang.org/x/crypto/md4"

	"github.com/yacm-app/yacm/internal/sshconn"
	"github.com/yacm-app/yacm/internal/store"
)

func TestRDPStore(t *testing.T) {
	a := newTestApp(t)
	n, err := a.SaveNode(store.Node{Name: "win", Session: &store.Session{Protocol: store.ProtoRDP, Host: "h",
		Tunnels: []store.Tunnel{{Type: "local", Port: 1, Host: "x", HostPort: 1}},
		RDP:     &store.RDPOptions{Size: "1920x1080", KeyboardLayout: 0x41a}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if n.Session.Port != 3389 || len(n.Session.Tunnels) != 0 || n.Session.RDP.KeyboardLayout != 0x41a {
		t.Fatalf("saved %+v", n.Session)
	}
	for _, bad := range []store.RDPOptions{{Size: "big"}, {Size: "100x100"}, {Scale: "zoom"}} {
		if _, err := a.SaveNode(store.Node{Name: "w", Session: &store.Session{Protocol: store.ProtoRDP, Host: "h", RDP: &bad}}, nil); err == nil {
			t.Errorf("%+v was saved", bad)
		}
	}
	if w, h := rdpSize(&store.RDPOptions{Size: "1280x800"}, 900, 700); w != 1280 || h != 800 {
		t.Fatal(w, h)
	}
	if w, h := rdpSize(nil, 900, 700); w != 900 || h != 700 {
		t.Fatal(w, h)
	}
}

// shadowServer starts a virtual X display and FreeRDP's shadow server on
// it, with NLA and one user (jsmith / Passw0rd). It skips the test when
// they are not installed (CI installs them on Linux).
func shadowServer(t *testing.T) int {
	t.Helper()
	xvfb, err1 := exec.LookPath("Xvfb")
	shadow, err2 := exec.LookPath("freerdp-shadow-cli3")
	if err1 != nil || err2 != nil {
		t.Skip("Xvfb and freerdp-shadow-cli3 are not installed")
	}
	dir := t.TempDir()
	r, w, _ := os.Pipe()
	x := exec.Command(xvfb, "-displayfd", "3", "-screen", "0", "1024x768x24", "-nolisten", "tcp")
	x.ExtraFiles = []*os.File{w}
	if err := x.Start(); err != nil {
		t.Fatal(err)
	}
	w.Close()
	t.Cleanup(func() { x.Process.Kill(); x.Wait() })
	line, err := bufio.NewReader(r).ReadString('\n')
	if err != nil {
		t.Fatalf("Xvfb: %v", err)
	}
	display := ":" + strings.TrimSpace(line)

	h := md4.New()
	for _, u := range utf16.Encode([]rune("Passw0rd")) {
		h.Write([]byte{byte(u), byte(u >> 8)})
	}
	sam := filepath.Join(dir, "sam")
	os.WriteFile(sam, []byte("jsmith:::"+hex.EncodeToString(h.Sum(nil))+":::\n"), 0o600)
	port := freeTCP(t)
	s := exec.Command(shadow, fmt.Sprintf("/port:%d", port), "/bind-address:127.0.0.1", "/sam-file:"+sam, "/sec:nla")
	s.Env = append(os.Environ(), "DISPLAY="+display, "HOME="+dir, "XDG_CONFIG_HOME="+dir)
	s.Stdout, s.Stderr = nil, nil
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Process.Kill(); s.Wait() })
	for i := 0; i < 100; i++ {
		if c, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port)); err == nil {
			c.Close()
			return port
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("the shadow server did not start")
	return 0
}

func TestRDPSession(t *testing.T) {
	port := shadowServer(t)
	a := newTestApp(t)
	var mu sync.Mutex
	var frames []DesktopFrame
	prompts := map[string]int{}
	var status []TabStatus
	a.emitter = func(name string, data any) {
		mu.Lock()
		defer mu.Unlock()
		switch name {
		case "desktop:frame":
			frames = append(frames, data.(DesktopFrame))
		case "tab:status":
			status = append(status, data.(TabStatus))
		case "prompt":
			p := data.(map[string]any)
			kind := p["kind"].(string)
			if kind == "secret" {
				kind += "/" + p["secret"].(sshconn.SecretRequest).Kind
			}
			prompts[kind]++
			switch kind {
			case "hostkey":
				go a.AnswerPrompt(p["id"].(string), PromptAnswer{Accept: true})
			case "secret/password":
				go a.AnswerPrompt(p["id"].(string), PromptAnswer{Accept: true, Value: "Passw0rd", Save: true})
			default:
				go a.AnswerPrompt(p["id"].(string), PromptAnswer{Accept: false})
			}
		}
	}
	n, err := a.SaveNode(store.Node{Name: "win", Session: &store.Session{Protocol: store.ProtoRDP, Host: "127.0.0.1", Port: port, User: "jsmith"}}, &SecretInput{Password: sp("wrong")})
	if err != nil {
		t.Fatal(err)
	}
	// The stored password is wrong: YACM asks, connects and saves the new one.
	id, err := a.Connect(ConnectRequest{NodeID: n.ID, Width: 800, Height: 600})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, a, id, "connected")
	for i := 0; i < 100; i++ {
		a.DesktopDrawn(id)
		mu.Lock()
		got := len(frames)
		mu.Unlock()
		if got > 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	mu.Lock()
	if len(frames) == 0 || frames[0].Width == 0 || len(frames[0].Rects) == 0 {
		t.Fatalf("frames %d", len(frames))
	}
	if prompts["hostkey"] != 1 || prompts["secret/password"] != 1 {
		t.Fatalf("prompts %v", prompts)
	}
	var summary string
	for _, s := range status {
		if s.State == "connected" {
			summary = s.Summary
		}
	}
	mu.Unlock()
	if !strings.Contains(summary, "Network Level Authentication") {
		t.Fatalf("summary %q", summary)
	}
	if a.secret(store.SecretPassword(n.ID)) != "Passw0rd" {
		t.Fatal("the new password was not saved")
	}
	if b, _ := os.ReadFile(filepath.Join(a.dataDir, "known_certificates")); !strings.Contains(string(b), fmt.Sprintf("127.0.0.1:%d SHA256:", port)) {
		t.Fatalf("known_certificates: %q", b)
	}
	for _, err := range []error{
		a.DesktopPointer(id, 10, 10, 1), a.DesktopPointer(id, 10, 10, 0),
		a.DesktopKey(id, "KeyA", 'a', true), a.DesktopKey(id, "KeyA", 'a', false),
		a.DesktopKey(id, "", 0x010000e9, true), a.DesktopSync(id, 2), a.Write(id, "dir\r"),
		a.DesktopRefresh(id),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := a.Disconnect(id); err != nil {
		t.Fatal(err)
	}
	waitState(t, a, id, "closed")
	a.CloseTab(id)

	// Again: the certificate is known now, and the password right.
	id, err = a.Connect(ConnectRequest{NodeID: n.ID, Width: 800, Height: 600})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, a, id, "connected")
	mu.Lock()
	if prompts["hostkey"] != 1 || prompts["secret/password"] != 1 {
		t.Fatalf("prompts %v", prompts)
	}
	mu.Unlock()
	a.CloseTab(id)
}

// An Entra ID account cannot pass NLA from here: YACM says what to do
// instead of asking for the password again; the login screen mode asks the
// NLA-only server for TLS and says that it wants NLA.
func TestRDPEntraAccount(t *testing.T) {
	port := shadowServer(t)
	a := newTestApp(t)
	var mu sync.Mutex
	prompts := 0
	errs := map[string]string{}
	a.emitter = func(name string, data any) {
		if name == "tab:status" {
			if st := data.(TabStatus); st.State == "error" {
				mu.Lock()
				errs[st.TabID] = st.Message
				mu.Unlock()
			}
			return
		}
		if name != "prompt" {
			return
		}
		p := data.(map[string]any)
		mu.Lock()
		if p["kind"] == "secret" {
			prompts++
		}
		mu.Unlock()
		go a.AnswerPrompt(p["id"].(string), PromptAnswer{Accept: p["kind"] == "hostkey"})
	}
	try := func(user string, o *store.RDPOptions) string {
		t.Helper()
		n, err := a.SaveNode(store.Node{Name: "win-" + user, Session: &store.Session{Protocol: store.ProtoRDP, Host: "127.0.0.1", Port: port, User: user, RDP: o}}, &SecretInput{Password: sp("x")})
		if err != nil {
			t.Fatal(err)
		}
		id, err := a.Connect(ConnectRequest{NodeID: n.ID, Width: 800, Height: 600})
		if err != nil {
			t.Fatal(err)
		}
		defer a.CloseTab(id)
		waitState(t, a, id, "error")
		mu.Lock()
		defer mu.Unlock()
		return errs[id]
	}
	if got := try(`AzureAD\icavar@example.onmicrosoft.com`, nil); !strings.Contains(got, "cannot take the password of a Microsoft Entra ID account") {
		t.Fatalf("entra: %q", got)
	}
	if got := try(`AzureAD\icavar@example.onmicrosoft.com`, &store.RDPOptions{SignIn: "logon"}); !strings.Contains(got, "set Sign-in to Automatic") {
		t.Fatalf("logon screen: %q", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if prompts != 0 {
		t.Fatalf("%d password prompts", prompts)
	}
}

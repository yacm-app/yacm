// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package core

import (
	"bytes"
	"crypto/des"
	"encoding/base64"
	"encoding/binary"
	"image/png"
	"io"
	"math/bits"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/yacm-app/yacm/internal/sshconn"
	"github.com/yacm-app/yacm/internal/store"
)

// vncTestServer serves one VNC connection: password login, a 4x2 screen
// with one red pixel, then it records what the client sends.
func vncTestServer(t *testing.T, password string) (int, <-chan []byte) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	got := make(chan []byte, 64)
	handle := func(nc net.Conn) {
		defer nc.Close()
		w := func(v ...any) {
			for _, x := range v {
				binary.Write(nc, binary.BigEndian, x)
			}
		}
		r := func(n int) []byte {
			b := make([]byte, n)
			if _, err := io.ReadFull(nc, b); err != nil {
				return nil
			}
			return b
		}
		nc.Write([]byte("RFB 003.008\n"))
		r(12)
		nc.Write([]byte{1, 2})
		r(1)
		challenge := []byte("fedcba9876543210")
		nc.Write(challenge)
		key := make([]byte, 8)
		copy(key, password)
		for i := range key {
			key[i] = bits.Reverse8(key[i])
		}
		blk, _ := des.NewCipher(key)
		want := make([]byte, 16)
		blk.Encrypt(want[:8], challenge[:8])
		blk.Encrypt(want[8:], challenge[8:])
		if !bytes.Equal(r(16), want) {
			w(uint32(1), uint32(5))
			nc.Write([]byte("wrong"))
			return
		}
		w(uint32(0))
		r(1)
		w(uint16(4), uint16(2), [16]byte{}, uint32(4))
		nc.Write([]byte("desk"))
		r(20) // pixel format
		hdr := r(4)
		r(4 * int(binary.BigEndian.Uint16(hdr[2:])))
		r(10) // first request
		w(uint8(0), uint8(0), uint16(1), uint16(1), uint16(0), uint16(1), uint16(1), int32(0))
		nc.Write([]byte{255, 0, 0, 0})
		for {
			typ := r(1)
			if typ == nil {
				return
			}
			var msg []byte
			switch typ[0] {
			case 3:
				msg = r(9)
				continue // update requests
			case 4:
				msg = r(7)
			case 5:
				msg = r(5)
			case 6:
				h := r(7)
				msg = append(h, r(int(binary.BigEndian.Uint32(h[3:])))...)
			default:
				return
			}
			got <- append(typ, msg...)
		}
	}
	go func() {
		for {
			nc, err := ln.Accept()
			if err != nil {
				return
			}
			go handle(nc)
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port, got
}

func TestVNCSession(t *testing.T) {
	a := newTestApp(t)
	var mu sync.Mutex
	var frames []DesktopFrame
	var status []TabStatus
	a.emitter = func(name string, data any) {
		mu.Lock()
		defer mu.Unlock()
		switch name {
		case "desktop:frame":
			frames = append(frames, data.(DesktopFrame))
		case "tab:status":
			status = append(status, data.(TabStatus))
		}
	}
	port, got := vncTestServer(t, "s3cret")
	n, err := a.SaveNode(store.Node{Name: "desk", Session: &store.Session{Protocol: store.ProtoVNC, Host: "127.0.0.1", Port: port}}, &SecretInput{Password: sp("s3cret")})
	if err != nil {
		t.Fatal(err)
	}
	id, err := a.Connect(ConnectRequest{NodeID: n.ID})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, a, id, "connected")

	// The first pictures: the whole screen, then the red pixel.
	var red bool
	for i := 0; i < 200 && !red; i++ {
		a.DesktopDrawn(id)
		mu.Lock()
		for _, f := range frames {
			if f.Width != 4 || f.Height != 2 {
				t.Fatalf("frame %+v", f)
			}
			for _, r := range f.Rects {
				b, _ := base64.StdEncoding.DecodeString(r.PNG)
				img, err := png.Decode(bytes.NewReader(b))
				if err != nil {
					t.Fatal(err)
				}
				if r.X <= 1 && r.Y <= 0 && r.X+r.W > 1 {
					cr, cg, _, _ := img.At(1-r.X+img.Bounds().Min.X, 0-r.Y+img.Bounds().Min.Y).RGBA()
					red = red || (cr == 0xffff && cg == 0)
				}
			}
		}
		mu.Unlock()
		time.Sleep(25 * time.Millisecond)
	}
	if !red {
		t.Fatal("no red pixel in the pictures")
	}
	mu.Lock()
	for _, s := range status {
		if s.State == "connected" && s.Summary != "VNC 3.8 · VNC password · no encryption" {
			t.Errorf("summary %q", s.Summary)
		}
	}
	mu.Unlock()

	if err := a.DesktopPointer(id, 3, 1, 1); err != nil {
		t.Fatal(err)
	}
	if err := a.DesktopKey(id, "", 0xffe3, true); err != nil {
		t.Fatal(err)
	}
	if err := a.Write(id, "a\r"); err != nil { // typed text: key presses
		t.Fatal(err)
	}
	if err := a.DesktopClipboard(id, "hello"); err != nil {
		t.Fatal(err)
	}
	want := [][]byte{
		{5, 1, 0, 3, 0, 1},
		{4, 1, 0, 0, 0, 0, 0xff, 0xe3},
		{4, 1, 0, 0, 0, 0, 0, 'a'}, {4, 0, 0, 0, 0, 0, 0, 'a'},
		{4, 1, 0, 0, 0, 0, 0xff, 0x0d}, {4, 0, 0, 0, 0, 0, 0xff, 0x0d},
		{6, 0, 0, 0, 0, 0, 0, 5, 'h', 'e', 'l', 'l', 'o'},
	}
	for i, w := range want {
		select {
		case g := <-got:
			if !bytes.Equal(g, w) {
				t.Fatalf("message %d: %v, want %v", i, g, w)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("message %d did not come", i)
		}
	}
	if err := a.Disconnect(id); err != nil {
		t.Fatal(err)
	}
	waitState(t, a, id, "closed")
}

func TestVNCViewOnlyAndWrongPassword(t *testing.T) {
	a := newTestApp(t)
	asked := make(chan bool, 1)
	a.emitter = func(name string, data any) {
		if name != "prompt" {
			return
		}
		p := data.(map[string]any)
		req := p["secret"].(sshconn.SecretRequest)
		if !req.Retry || req.Kind != "password" {
			t.Errorf("prompt %+v", req)
		}
		asked <- true
		go a.AnswerPrompt(p["id"].(string), PromptAnswer{Accept: true, Value: "right", Save: true})
	}
	port, got := vncTestServer(t, "right")
	n, err := a.SaveNode(store.Node{Name: "desk", Session: &store.Session{Protocol: store.ProtoVNC, Host: "127.0.0.1", Port: port, VNC: &store.VNCOptions{ViewOnly: true}}}, &SecretInput{Password: sp("right")})
	if err != nil {
		t.Fatal(err)
	}
	id, err := a.Connect(ConnectRequest{NodeID: n.ID})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, a, id, "connected")
	_ = a.DesktopPointer(id, 1, 1, 1)
	_ = a.DesktopKey(id, "", 'x', true)
	if err := a.Write(id, "x"); err == nil {
		t.Fatal("typing into a view-only session worked")
	}
	select {
	case g := <-got:
		t.Fatalf("a view-only session sent %v", g)
	case <-time.After(300 * time.Millisecond):
	}
	a.CloseTab(id)

	port2, _ := vncTestServer(t, "right")
	n2, err := a.SaveNode(store.Node{Name: "desk2", Session: &store.Session{Protocol: store.ProtoVNC, Host: "127.0.0.1", Port: port2}}, &SecretInput{Password: sp("wrong")})
	if err != nil {
		t.Fatal(err)
	}
	if n2.Session.VNC != nil {
		t.Fatalf("VNC options %+v", n2.Session.VNC)
	}
	// The stored password is refused: YACM asks, connects again and saves
	// the new one.
	id2, err := a.Connect(ConnectRequest{NodeID: n2.ID})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, a, id2, "connected")
	<-asked
	if a.secret(store.SecretPassword(n2.ID)) != "right" {
		t.Fatal("the new password was not saved")
	}
	a.CloseTab(id2)
}

func TestVNCStore(t *testing.T) {
	a := newTestApp(t)
	n, err := a.SaveNode(store.Node{Name: "v", Session: &store.Session{Protocol: store.ProtoVNC, Host: "h", Tunnels: []store.Tunnel{{Type: "local", Port: 1, Host: "x", HostPort: 1}}, VNC: &store.VNCOptions{Scale: "none"}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if n.Session.Port != 5900 || len(n.Session.Tunnels) != 0 || n.Session.VNC.Scale != "none" {
		t.Fatalf("saved %+v", n.Session)
	}
	if _, err := a.SaveNode(store.Node{Name: "v", Session: &store.Session{Protocol: store.ProtoVNC, Host: "h", VNC: &store.VNCOptions{Scale: "zoom"}}}, nil); err == nil {
		t.Fatal("an unknown scaling was saved")
	}
}

func TestVNCThroughJumpHost(t *testing.T) {
	a, _ := fileTestApp(t) // accepts the jump host's key
	jumpPort := shellDevice(t, true)
	port, got := vncTestServer(t, "pw-vnc")
	n, err := a.SaveNode(store.Node{Name: "desk", Session: &store.Session{Protocol: store.ProtoVNC, Host: "127.0.0.1", Port: port,
		Jump: []store.JumpHost{{Host: "127.0.0.1", Port: jumpPort, User: "admin", Auth: store.AuthPassword}}}},
		&SecretInput{Password: sp("pw-vnc"), Jump: map[string]*string{"0": sp("pw")}})
	if err != nil {
		t.Fatal(err)
	}
	if eff, _ := a.store.Effective(n); len(eff.Hops) != 1 {
		t.Fatalf("the jump host is not used: %+v", eff)
	}
	id, err := a.Connect(ConnectRequest{NodeID: n.ID})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, a, id, "connected")
	if err := a.DesktopKey(id, "", 'q', true); err != nil {
		t.Fatal(err)
	}
	select {
	case g := <-got:
		if !bytes.Equal(g, []byte{4, 1, 0, 0, 0, 0, 0, 'q'}) {
			t.Fatalf("got %v", g)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the key did not arrive through the jump host")
	}
	a.CloseTab(id)
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package sshconn

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/yacm-app/yacm/internal/store"
)

func TestParseDisplay(t *testing.T) {
	for _, c := range []struct {
		in, network, addr, number string
		screen                    uint32
	}{
		{"localhost:10.0", "tcp", "localhost:6010", "10", 0},
		{"192.0.2.7:1.2", "tcp", "192.0.2.7:6001", "1", 2},
		{"[::1]:0", "tcp", "[::1]:6000", "0", 0},
		{"/private/tmp/com.apple.launchd.x/org.xquartz:0", "unix", "/private/tmp/com.apple.launchd.x/org.xquartz:0", "0", 0},
	} {
		d, err := parseDisplay(c.in)
		if err != nil || d.network != c.network || d.addr != c.addr || d.number != c.number || d.screen != c.screen {
			t.Errorf("%s: %+v %v", c.in, d, err)
		}
	}
	d, err := parseDisplay(":0")
	if err != nil || (runtime.GOOS != "windows" && d.addr != "/tmp/.X11-unix/X0") {
		t.Errorf(":0: %+v %v", d, err)
	}
	for _, bad := range []string{"", "localhost", "host:x", "host:0.y"} {
		if _, err := parseDisplay(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

// x11Setup is the connection setup an X program sends (little endian).
func x11Setup(name string, data []byte) []byte {
	b := make([]byte, 12)
	b[0] = 'l'
	binary.LittleEndian.PutUint16(b[2:], 11)
	binary.LittleEndian.PutUint16(b[6:], uint16(len(name)))
	binary.LittleEndian.PutUint16(b[8:], uint16(len(data)))
	b = append(b, name...)
	b = append(b, make([]byte, pad4(len(name)))...)
	b = append(b, data...)
	return append(b, make([]byte, pad4(len(data)))...)
}

func TestRewriteX11Setup(t *testing.T) {
	fake := bytes.Repeat([]byte{1}, 16)
	real := bytes.Repeat([]byte{9}, 16)
	out, err := rewriteX11Setup(bytes.NewReader(x11Setup(x11AuthProto, fake)), fake, real)
	if err != nil || !bytes.Equal(out, x11Setup(x11AuthProto, real)) {
		t.Fatalf("%x %v", out, err)
	}
	out, err = rewriteX11Setup(bytes.NewReader(x11Setup(x11AuthProto, fake)), fake, nil)
	if err != nil || !bytes.Equal(out, x11Setup("", nil)) {
		t.Fatalf("without a local cookie: %x %v", out, err)
	}
	if _, err := rewriteX11Setup(bytes.NewReader(x11Setup(x11AuthProto, real)), fake, real); err == nil {
		t.Fatal("a wrong cookie was let through")
	}
}

// An SSH server that grants X11 forwarding and then, like a program on it,
// opens an X11 connection back: it must reach the local X server with the
// real cookie instead of the made-up one.
func TestX11Forwarding(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a Unix socket as the X server")
	}
	// The local "X server".
	// A socket path, as on macOS; short, for the limit on socket paths.
	dir, err := os.MkdirTemp("", "x11")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "org.xquartz:0")
	xs, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer xs.Close()
	got := make(chan []byte, 1)
	go func() {
		c, err := xs.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		b := make([]byte, len(x11Setup(x11AuthProto, make([]byte, 16))))
		if _, err := io.ReadFull(c, b); err == nil {
			got <- b
			c.Write([]byte("X-OK"))
		}
	}()
	real := bytes.Repeat([]byte{7}, 16)
	old := realCookie
	realCookie = func(x11Display) []byte { return real }
	defer func() { realCookie = old }()

	cfg := &ssh.ServerConfig{PasswordCallback: func(ssh.ConnMetadata, []byte) (*ssh.Permissions, error) { return nil, nil }}
	cfg.AddHostKey(newSigner(t))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	reply := make(chan []byte, 1)
	go func() {
		nc, err := ln.Accept()
		if err != nil {
			return
		}
		sc, chans, reqs, err := ssh.NewServerConn(nc, cfg)
		if err != nil {
			return
		}
		go ssh.DiscardRequests(reqs)
		for nch := range chans {
			ch, creqs, err := nch.Accept()
			if err != nil {
				continue
			}
			go func() {
				var cookie []byte
				for req := range creqs {
					switch req.Type {
					case "x11-req":
						var r struct {
							Single bool
							Proto  string
							Cookie string
							Screen uint32
						}
						_ = ssh.Unmarshal(req.Payload, &r)
						cookie, _ = hex.DecodeString(r.Cookie)
						req.Reply(true, nil)
					case "pty-req":
						req.Reply(true, nil)
					case "shell":
						req.Reply(true, nil)
						io.WriteString(ch, "$ ")
						// A program on the server opens its X11 connection.
						x, xr, err := sc.OpenChannel("x11", ssh.Marshal(struct {
							Host string
							Port uint32
						}{"127.0.0.1", 40000}))
						if err != nil {
							t.Errorf("x11 channel: %v", err)
							return
						}
						go ssh.DiscardRequests(xr)
						x.Write(x11Setup(x11AuthProto, cookie))
						b := make([]byte, 4)
						io.ReadFull(x, b)
						reply <- b
						x.Close()
					default:
						req.Reply(false, nil)
					}
				}
			}()
		}
	}()
	h, p, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(p)
	var mu sync.Mutex
	var status []string
	c, err := Dial(context.Background(), Config{
		Hops:       []Hop{{Host: h, Port: port, User: "u", Auth: store.AuthPassword, Password: "x"}},
		KnownHosts: NewKnownHosts(filepath.Join(t.TempDir(), "kh"), false), Prompter: &fakePrompter{acceptKey: true},
		X11:    &X11{Display: sock},
		Status: func(m string) { mu.Lock(); status = append(status, m); mu.Unlock() },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	select {
	case b := <-got:
		if !bytes.Equal(b, x11Setup(x11AuthProto, real)) {
			t.Fatalf("the X server got %x", b)
		}
	case <-time.After(10 * time.Second):
		mu.Lock()
		defer mu.Unlock()
		t.Fatalf("no X11 connection reached the X server (%v)", status)
	}
	select {
	case b := <-reply:
		if string(b) != "X-OK" {
			t.Fatalf("reply %q", b)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no reply from the X server through the tunnel")
	}
}

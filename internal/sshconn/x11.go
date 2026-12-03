// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package sshconn

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// X11 forwarding, as ssh -X: the server runs graphical programs and sends
// their X11 connections back through the SSH connection to the X server of
// this computer (the desktop on Linux, XQuartz on macOS, VcXsrv or Xming on
// Windows).
//
// Like OpenSSH, the server gets a made-up cookie; YACM checks it on every
// connection the server opens and puts the real cookie of the local X server
// (from xauth, if it has one) in its place, so the real one never leaves
// this computer.

// X11 is the local X server; Display "" uses $DISPLAY (on Windows, where
// it is rarely set, localhost:0).
type X11 struct {
	Display string
}

const x11AuthProto = "MIT-MAGIC-COOKIE-1"

// x11Display is where the local X server listens.
type x11Display struct {
	network, addr string
	number        string // the display number, for xauth
	screen        uint32
	name          string // as given
}

// parseDisplay reads ":0", ":0.1", "unix:0", "localhost:10.0",
// "host:0", "[::1]:0" and a socket path ("/tmp/…/org.xquartz:0", macOS).
func parseDisplay(d string) (x11Display, error) {
	out := x11Display{name: d}
	if d == "" {
		return out, errors.New("no X display: set DISPLAY or the X display of the session")
	}
	if strings.HasPrefix(d, "/") {
		// XQuartz: a socket path that ends in :N.
		out.network, out.addr = "unix", d
		if i := strings.LastIndex(d, ":"); i >= 0 {
			out.number = strings.SplitN(d[i+1:], ".", 2)[0]
		}
		return out, nil
	}
	i := strings.LastIndex(d, ":")
	if i < 0 {
		return out, fmt.Errorf("X display %q: expected host:display, like localhost:0", d)
	}
	host, rest := d[:i], d[i+1:]
	num, scr, _ := strings.Cut(rest, ".")
	n, err := strconv.Atoi(num)
	if err != nil || n < 0 || n > 1000 {
		return out, fmt.Errorf("X display %q: the display number is not a number", d)
	}
	out.number = num
	if scr != "" {
		s, err := strconv.ParseUint(scr, 10, 16)
		if err != nil {
			return out, fmt.Errorf("X display %q: the screen is not a number", d)
		}
		out.screen = uint32(s)
	}
	host = strings.Trim(host, "[]")
	if host == "" || host == "unix" {
		if runtime.GOOS == "windows" {
			out.network, out.addr = "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(6000+n))
			return out, nil
		}
		out.network, out.addr = "unix", "/tmp/.X11-unix/X"+num
		return out, nil
	}
	out.network, out.addr = "tcp", net.JoinHostPort(host, strconv.Itoa(6000+n))
	return out, nil
}

// localDisplay picks the display to use.
func localDisplay(cfg *X11) string {
	if cfg != nil && strings.TrimSpace(cfg.Display) != "" {
		return strings.TrimSpace(cfg.Display)
	}
	if d := os.Getenv("DISPLAY"); d != "" {
		return d
	}
	if runtime.GOOS == "windows" {
		return "localhost:0"
	}
	return ""
}

// realCookie asks xauth for the local X server's cookie; none (nil) is
// fine for X servers without access control (VcXsrv with -ac, many local
// setups).
var realCookie = func(d x11Display) []byte {
	if d.number == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "xauth", "list", d.name).Output()
	if err != nil {
		return nil
	}
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) == 3 && f[1] == x11AuthProto {
			if b, err := hex.DecodeString(f[2]); err == nil {
				return b
			}
		}
	}
	return nil
}

// startX11 asks the server for X11 forwarding on the session and handles
// the connections it opens. It must run before the shell starts.
func startX11(client *ssh.Client, sess *ssh.Session, cfg *X11, status func(string)) error {
	disp, err := parseDisplay(localDisplay(cfg))
	if err != nil {
		return err
	}
	fake := make([]byte, 16)
	if _, err := rand.Read(fake); err != nil {
		return err
	}
	chans := client.HandleChannelOpen("x11")
	if chans == nil {
		return errors.New("X11 forwarding is already set up on this connection")
	}
	req := struct {
		Single bool
		Proto  string
		Cookie string
		Screen uint32
	}{false, x11AuthProto, hex.EncodeToString(fake), disp.screen}
	ok, err := sess.SendRequest("x11-req", true, ssh.Marshal(&req))
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("the server does not allow X11 forwarding (X11Forwarding in sshd_config, and xauth on the server)")
	}
	real := realCookie(disp)
	go func() {
		for nc := range chans {
			go func(nc ssh.NewChannel) {
				if err := x11Connection(nc, disp, fake, real); err != nil && status != nil {
					status("X11: " + err.Error())
				}
			}(nc)
		}
	}()
	return nil
}

func x11Connection(nc ssh.NewChannel, disp x11Display, fake, real []byte) error {
	local, err := net.DialTimeout(disp.network, disp.addr, 5*time.Second)
	if err != nil {
		_ = nc.Reject(ssh.ConnectionFailed, "no X server")
		return fmt.Errorf("no X server at %s (start one: XQuartz on macOS, VcXsrv or Xming on Windows): %v", disp.name, err)
	}
	ch, reqs, err := nc.Accept()
	if err != nil {
		local.Close()
		return err
	}
	go ssh.DiscardRequests(reqs)
	defer ch.Close()
	defer local.Close()
	setup, err := rewriteX11Setup(ch, fake, real)
	if err != nil {
		return err
	}
	if _, err := local.Write(setup); err != nil {
		return err
	}
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(local, ch); closeWrite(local); done <- struct{}{} }()
	go func() { _, _ = io.Copy(ch, local); _ = ch.CloseWrite(); done <- struct{}{} }()
	<-done
	<-done
	return nil
}

func closeWrite(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	}
}

func pad4(n int) int { return (4 - n%4) % 4 }

// rewriteX11Setup reads the X11 connection setup the program sends, checks
// the made-up cookie and returns the setup with the real one (or none).
func rewriteX11Setup(r io.Reader, fake, real []byte) ([]byte, error) {
	hdr := make([]byte, 12)
	if _, err := io.ReadFull(r, hdr); err != nil {
		return nil, err
	}
	var bo binary.ByteOrder
	switch hdr[0] {
	case 'B':
		bo = binary.BigEndian
	case 'l':
		bo = binary.LittleEndian
	default:
		return nil, errors.New("not an X11 connection")
	}
	nameLen, dataLen := int(bo.Uint16(hdr[6:])), int(bo.Uint16(hdr[8:]))
	body := make([]byte, nameLen+pad4(nameLen)+dataLen+pad4(dataLen))
	if _, err := io.ReadFull(r, body); err != nil {
		return nil, err
	}
	name := string(body[:nameLen])
	data := body[nameLen+pad4(nameLen) : nameLen+pad4(nameLen)+dataLen]
	if name != x11AuthProto || !bytes.Equal(data, fake) {
		return nil, errors.New("refused an X11 connection with the wrong cookie")
	}
	rname := ""
	if len(real) > 0 {
		rname = x11AuthProto
	}
	out := make([]byte, 12, 12+len(rname)+pad4(len(rname))+len(real)+pad4(len(real)))
	copy(out, hdr)
	bo.PutUint16(out[6:], uint16(len(rname)))
	bo.PutUint16(out[8:], uint16(len(real)))
	out = append(out, rname...)
	out = append(out, make([]byte, pad4(len(rname)))...)
	out = append(out, real...)
	out = append(out, make([]byte, pad4(len(real)))...)
	return out, nil
}

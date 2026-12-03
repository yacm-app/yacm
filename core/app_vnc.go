// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package core

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/png"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/yacm-app/yacm/internal/applog"
	"github.com/yacm-app/yacm/internal/rfb"
	"github.com/yacm-app/yacm/internal/sshconn"
	"github.com/yacm-app/yacm/internal/store"
)

// vncConn is the connection of a VNC tab. It is a conn so the tab code can
// close it; typed text (Type to many, saved commands) becomes key presses.
type vncConn struct {
	c        *rfb.Client
	viewOnly bool

	mu      sync.Mutex
	dirty   []image.Rectangle
	resized bool
	waiting bool // a picture was sent and the UI has not said it is drawn
	sentAt  time.Time
	kick    chan struct{}
	done    chan struct{}
	once    sync.Once
}

func (v *vncConn) Read([]byte) (int, error) { return 0, errors.New("a VNC session has no text") }
func (v *vncConn) Resize(int, int) error    { return nil }
func (v *vncConn) SendBreak() error         { return errors.New("a VNC session has no break") }

func (v *vncConn) Close() error {
	v.once.Do(func() { close(v.done) })
	return v.c.Close()
}

// Write types text: each character as a key press and release.
func (v *vncConn) Write(b []byte) (int, error) {
	if v.viewOnly {
		return 0, errors.New("the session is view only")
	}
	for _, r := range string(b) {
		k := keysymOf(r)
		if err := v.c.Key(k, true); err != nil {
			return 0, err
		}
		if err := v.c.Key(k, false); err != nil {
			return 0, err
		}
	}
	return len(b), nil
}

// keysymOf is the X11 keysym that types r.
func keysymOf(r rune) uint32 {
	switch {
	case r == '\r' || r == '\n':
		return 0xff0d
	case r == '\t':
		return 0xff09
	case r == '\b' || r == 0x7f:
		return 0xff08
	case r == 0x1b:
		return 0xff1b
	case (r >= 0x20 && r <= 0x7e) || (r >= 0xa0 && r <= 0xff):
		return uint32(r)
	}
	return 0x01000000 | uint32(r)
}

func (v *vncConn) changed(rects []image.Rectangle, resized bool) {
	v.mu.Lock()
	v.dirty = append(v.dirty, rects...)
	if resized {
		v.resized = true
	}
	v.mu.Unlock()
	select {
	case v.kick <- struct{}{}:
	default:
	}
}

// drawn is the UI saying it has drawn the last picture.
func (v *vncConn) drawn() {
	v.mu.Lock()
	v.waiting = false
	v.mu.Unlock()
	select {
	case v.kick <- struct{}{}:
	default:
	}
}

// vncRect is a changed part of the screen as a PNG picture.
type vncRect struct {
	X   int    `json:"x"`
	Y   int    `json:"y"`
	W   int    `json:"w"`
	H   int    `json:"h"`
	PNG string `json:"png"` // base64
}

// VNCFrame is emitted as "vnc:frame".
type VNCFrame struct {
	TabID  string    `json:"tabId"`
	Width  int       `json:"width"`
	Height int       `json:"height"`
	Rects  []vncRect `json:"rects"`
}

// Pictures go out at most this often, and one at a time: the next waits
// until the UI has drawn the last (or a second has passed).
const (
	vncFrameGap  = 33 * time.Millisecond
	vncDrawnWait = time.Second
)

// sendFrames sends the changed parts of the screen to the UI.
func (a *App) sendFrames(t *tab, v *vncConn) {
	tick := time.NewTicker(vncFrameGap)
	defer tick.Stop()
	for {
		select {
		case <-v.done:
			return
		case <-v.kick:
		case <-tick.C:
		}
		v.mu.Lock()
		if len(v.dirty) == 0 && !v.resized || time.Since(v.sentAt) < vncFrameGap || (v.waiting && time.Since(v.sentAt) < vncDrawnWait) {
			v.mu.Unlock()
			continue
		}
		rects := mergeRects(v.dirty)
		v.dirty, v.resized, v.waiting, v.sentAt = nil, false, true, time.Now()
		v.mu.Unlock()
		w, h := v.c.Size()
		f := VNCFrame{TabID: t.id, Width: w, Height: h}
		for _, r := range rects {
			img := v.c.Picture(r)
			if img.Rect.Empty() {
				continue
			}
			var b bytes.Buffer
			if err := (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&b, img); err != nil {
				continue
			}
			f.Rects = append(f.Rects, vncRect{X: r.Min.X, Y: r.Min.Y, W: r.Dx(), H: r.Dy(), PNG: base64.StdEncoding.EncodeToString(b.Bytes())})
		}
		a.emit("vnc:frame", f)
	}
}

// mergeRects joins overlapping changes; many small ones become one.
func mergeRects(rs []image.Rectangle) []image.Rectangle {
	var out []image.Rectangle
	for _, r := range rs {
		if r.Empty() {
			continue
		}
		for i := 0; i < len(out); {
			if out[i].Overlaps(r) || out[i].In(r) || r.In(out[i]) {
				r = r.Union(out[i])
				out = append(out[:i], out[i+1:]...)
				i = 0
				continue
			}
			i++
		}
		out = append(out, r)
	}
	if len(out) > 24 {
		all := out[0]
		for _, r := range out[1:] {
			all = all.Union(r)
		}
		return []image.Rectangle{all}
	}
	return out
}

// dialVNC opens the network connection: through the jump hosts, the
// outbound proxy or straight.
func (a *App) dialVNC(ctx context.Context, t *tab, node *store.Node, eff *store.Effective, timeout time.Duration) (net.Conn, string, error) {
	ss := node.Session
	addr := net.JoinHostPort(ss.Host, strconv.Itoa(ss.Port))
	if timeout == 0 {
		timeout = 15 * time.Second
	}
	if len(eff.Hops) > 0 {
		if eff.Onward != "" {
			return nil, "", fmt.Errorf("the jump host %s goes on with a command; VNC needs TCP forwarding on it", eff.OnwardVia)
		}
		hops := a.jumpHops(t, node, eff)
		if p := proxyText(eff); p != "" {
			a.tabLog(t, "connecting %s", p)
		}
		tun, err := sshconn.DialTCP(ctx, sshconn.Config{
			Hops: hops, Profile: store.AlgoSecure, ConnectTimeout: timeout,
			KnownHosts: a.kh, Prompter: tabPrompter{a, t.id, node.Name},
			SaveSecret: func(name, v string) error { return a.vault.Set(name, v) },
			SaveUser:   a.saveUser,
			Status:     func(m string) { a.tabLog(t, "%s", m) },
			Dial:       a.proxyDial(eff),
		}, addr)
		if err != nil {
			return nil, "", err
		}
		last := hops[len(hops)-1]
		a.tabLog(t, "VNC to %s through %s (encrypted up to the jump host)", addr, last.Label())
		return tun, "through jump host " + last.Host, nil
	}
	if dial := a.proxyDial(eff); dial != nil {
		a.tabLog(t, "connecting to %s (VNC) %s…", addr, proxyText(eff))
		nc, err := dial(ctx, addr, timeout)
		return nc, "through a proxy", err
	}
	a.tabLog(t, "connecting to %s (VNC)…", addr)
	d := net.Dialer{Timeout: timeout}
	nc, err := d.DialContext(ctx, "tcp", addr)
	return nc, "", err
}

// connectVNC connects and logs in; a refused password is asked again.
func (a *App) connectVNC(ctx context.Context, t *tab, node *store.Node, eff *store.Effective, timeout time.Duration) (*rfb.Client, string, error) {
	ss := node.Session
	opts := store.VNCOptions{}
	if ss.VNC != nil {
		opts = *ss.VNC
	}
	p := tabPrompter{a, t.id, node.Name}
	pass := a.secret(eff.PasswordKey)
	user := eff.User
	key := a.savableKey(node, eff.PasswordKey)
	for try := 0; ; try++ {
		nc, via, err := a.dialVNC(ctx, t, node, eff, timeout)
		if err != nil {
			return nil, "", err
		}
		asked := false
		var save bool
		creds := func(ctx context.Context, needUser bool) (string, string, error) {
			if needUser && user == "" {
				u, _, err := p.Secret(ctx, sshconn.SecretRequest{Kind: "username", Title: "User name", Message: fmt.Sprintf("User on %s (macOS Screen Sharing)", ss.Host)})
				if err != nil {
					return "", "", err
				}
				user = u
				if k := userKey(node, -1); k != "" {
					_ = a.saveUser(k, u)
				}
			}
			if pass == "" || try > 0 {
				msg := "VNC password of " + ss.Host
				if needUser {
					msg = fmt.Sprintf("Password of %s on %s", user, ss.Host)
				}
				v, s, err := p.Secret(ctx, sshconn.SecretRequest{Kind: "password", Title: "VNC password", Message: msg, Retry: try > 0, CanSave: key != ""})
				if err != nil {
					return "", "", err
				}
				pass, save, asked = v, s, true
			}
			return user, pass, nil
		}
		hctx, cancel := context.WithTimeout(ctx, 2*time.Minute) // time to type a password
		c, err := rfb.Connect(hctx, nc, rfb.Config{Credentials: creds, Exclusive: opts.Exclusive})
		cancel()
		if err == nil {
			if asked && save && key != "" {
				_ = a.vault.Set(key, pass)
			}
			return c, via, nil
		}
		nc.Close()
		if !errors.Is(err, rfb.ErrAuth) || try >= 2 || ctx.Err() != nil {
			return nil, "", err
		}
		a.tabLog(t, "%v", err)
	}
}

// runVNC is the life of a VNC tab after the local commands.
func (a *App) runVNC(ctx context.Context, t *tab, node *store.Node, eff *store.Effective) {
	ss := node.Session
	c, via, err := a.connectVNC(ctx, t, node, eff, time.Duration(ss.ConnectTimeout)*time.Second)
	if err != nil {
		if ctx.Err() != nil {
			a.setState(t, "closed", "cancelled")
		} else {
			a.setState(t, "error", err.Error())
		}
		a.afterCommands(t)
		return
	}
	v := &vncConn{c: c, viewOnly: ss.VNC != nil && ss.VNC.ViewOnly, kick: make(chan struct{}, 1), done: make(chan struct{})}
	c.OnUpdate = func(r []image.Rectangle) { v.changed(r, false) }
	c.OnResize = func(int, int) { v.changed(nil, true) }
	c.OnCutText = func(s string) { a.emit("vnc:clipboard", map[string]string{"tabId": t.id, "text": s}) }
	c.OnBell = func() { a.emit("vnc:bell", map[string]string{"tabId": t.id}) }
	t.mu.Lock()
	t.conn = v
	t.mu.Unlock()
	summary := fmt.Sprintf("VNC %s · %s", c.Version, c.Auth)
	if c.Auth == "VNC password" || c.Auth == "no password" {
		summary += " · no encryption"
	}
	if via != "" {
		summary += " · " + via
	}
	if c.Name != "" {
		a.tabLog(t, "desktop: %s", c.Name)
	}
	w, h := c.Size()
	a.emit("tab:status", TabStatus{TabID: t.id, State: "connected", Summary: summary})
	t.mu.Lock()
	t.state = "connected"
	t.mu.Unlock()
	applog.Infof("session %s (vnc %s:%d): connected, %dx%d", node.Name, ss.Host, ss.Port, w, h)
	a.rememberTeamTarget(t)
	v.changed([]image.Rectangle{image.Rect(0, 0, w, h)}, true)
	go a.sendFrames(t, v)

	err = c.Run()
	a.closeConn(t, true)
	v.Close()
	switch {
	case ctx.Err() != nil:
		a.setState(t, "closed", "disconnected")
	case err != nil && !errors.Is(err, net.ErrClosed) && err.Error() != "EOF":
		a.setState(t, "closed", "connection closed: "+err.Error())
	default:
		a.setState(t, "closed", "connection closed")
	}
	a.afterCommands(t)
}

// vncOf returns the VNC connection of a tab.
func (a *App) vncOf(tabID string) (*vncConn, error) {
	t, err := a.getTab(tabID)
	if err != nil {
		return nil, err
	}
	t.mu.Lock()
	c := t.conn
	t.mu.Unlock()
	v, ok := c.(*vncConn)
	if !ok {
		return nil, errors.New("not a connected VNC session")
	}
	return v, nil
}

// VNCPointer moves the pointer of a VNC tab; buttons: 1 left, 2 middle,
// 4 right, 8 and 16 the wheel.
func (a *App) VNCPointer(tabID string, x, y, buttons int) error {
	v, err := a.vncOf(tabID)
	if err != nil || v.viewOnly {
		return err
	}
	return v.c.Pointer(x, y, uint8(buttons&0xff))
}

// VNCKey presses (down) or releases a key, as an X11 keysym.
func (a *App) VNCKey(tabID string, keysym uint32, down bool) error {
	v, err := a.vncOf(tabID)
	if err != nil || v.viewOnly {
		return err
	}
	return v.c.Key(keysym, down)
}

// VNCClipboard puts text on the clipboard of the remote desktop.
func (a *App) VNCClipboard(tabID, text string) error {
	v, err := a.vncOf(tabID)
	if err != nil || v.viewOnly {
		return err
	}
	return v.c.CutText(text)
}

// VNCDrawn says the UI has drawn the last picture.
func (a *App) VNCDrawn(tabID string) {
	if v, err := a.vncOf(tabID); err == nil {
		v.drawn()
	}
}

// VNCRefresh sends the whole screen again.
func (a *App) VNCRefresh(tabID string) error {
	v, err := a.vncOf(tabID)
	if err != nil {
		return err
	}
	w, h := v.c.Size()
	v.changed([]image.Rectangle{image.Rect(0, 0, w, h)}, true)
	return v.c.Request(false)
}

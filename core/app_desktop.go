// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package core

// Remote desktop tabs (VNC and RDP): the backend keeps the screen and
// sends the changed parts to the UI as PNG pictures; the UI sends the mouse
// and the keys back.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/png"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/yacm-app/yacm/internal/applog"
	"github.com/yacm-app/yacm/internal/sshconn"
	"github.com/yacm-app/yacm/internal/store"
)

// screen is a remote desktop connection.
type screen interface {
	Size() (int, int)
	Picture(image.Rectangle) *image.RGBA
	// Pointer: buttons 1 left, 2 middle, 4 right, 8 and 16 the wheel.
	Pointer(x, y, buttons int) error
	// Key: the KeyboardEvent.code and the X11 keysym of the key.
	Key(code string, keysym uint32, down bool) error
	Type(text string) error
	Clipboard(text string) error
	Sync(locks int) error
	Refresh() error
	Close() error
}

// desktopConn is the connection of a desktop tab. It is a conn so the tab
// code can close it; typed text (Type the clipboard) becomes key presses.
type desktopConn struct {
	s        screen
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

func newDesktopConn(s screen, viewOnly bool) *desktopConn {
	return &desktopConn{s: s, viewOnly: viewOnly, kick: make(chan struct{}, 1), done: make(chan struct{})}
}

func (v *desktopConn) Read([]byte) (int, error) {
	return 0, errors.New("a desktop session has no text")
}
func (v *desktopConn) Resize(int, int) error { return nil }
func (v *desktopConn) SendBreak() error      { return errors.New("a desktop session has no break") }

func (v *desktopConn) Close() error {
	v.once.Do(func() { close(v.done) })
	return v.s.Close()
}

func (v *desktopConn) Write(b []byte) (int, error) {
	if v.viewOnly {
		return 0, errors.New("the session is view only")
	}
	if err := v.s.Type(string(b)); err != nil {
		return 0, err
	}
	return len(b), nil
}

func (v *desktopConn) changed(rects []image.Rectangle, resized bool) {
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
func (v *desktopConn) drawn() {
	v.mu.Lock()
	v.waiting = false
	v.mu.Unlock()
	select {
	case v.kick <- struct{}{}:
	default:
	}
}

// desktopRect is a changed part of the screen as a PNG picture.
type desktopRect struct {
	X   int    `json:"x"`
	Y   int    `json:"y"`
	W   int    `json:"w"`
	H   int    `json:"h"`
	PNG string `json:"png"` // base64
}

// DesktopFrame is emitted as "desktop:frame".
type DesktopFrame struct {
	TabID  string        `json:"tabId"`
	Width  int           `json:"width"`
	Height int           `json:"height"`
	Rects  []desktopRect `json:"rects"`
}

// DesktopCursor is emitted as "desktop:cursor": the shape of the remote
// mouse pointer. PNG empty: the default arrow; Hidden: none.
type DesktopCursor struct {
	TabID  string `json:"tabId"`
	PNG    string `json:"png"`
	X      int    `json:"x"`
	Y      int    `json:"y"`
	Hidden bool   `json:"hidden"`
}

// Pictures go out at most this often, and one at a time: the next waits
// until the UI has drawn the last (or a second has passed).
const (
	frameGap  = 33 * time.Millisecond
	drawnWait = time.Second
)

func encodePNG(img image.Image) string {
	var b bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&b, img); err != nil {
		return ""
	}
	return base64.StdEncoding.EncodeToString(b.Bytes())
}

// sendFrames sends the changed parts of the screen to the UI.
func (a *App) sendFrames(t *tab, v *desktopConn) {
	tick := time.NewTicker(frameGap)
	defer tick.Stop()
	for {
		select {
		case <-v.done:
			return
		case <-v.kick:
		case <-tick.C:
		}
		v.mu.Lock()
		if len(v.dirty) == 0 && !v.resized || time.Since(v.sentAt) < frameGap || (v.waiting && time.Since(v.sentAt) < drawnWait) {
			v.mu.Unlock()
			continue
		}
		rects := mergeRects(v.dirty)
		v.dirty, v.resized, v.waiting, v.sentAt = nil, false, true, time.Now()
		v.mu.Unlock()
		w, h := v.s.Size()
		f := DesktopFrame{TabID: t.id, Width: w, Height: h}
		for _, r := range rects {
			img := v.s.Picture(r)
			if img.Rect.Empty() {
				continue
			}
			if p := encodePNG(img); p != "" {
				f.Rects = append(f.Rects, desktopRect{X: r.Min.X, Y: r.Min.Y, W: img.Rect.Dx(), H: img.Rect.Dy(), PNG: p})
			}
		}
		a.emit("desktop:frame", f)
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

// dialDesktop opens the network connection of a VNC or RDP session:
// through the jump hosts, the outbound proxy or straight.
func (a *App) dialDesktop(ctx context.Context, t *tab, node *store.Node, eff *store.Effective, timeout time.Duration, what string) (net.Conn, string, error) {
	ss := node.Session
	addr := net.JoinHostPort(ss.Host, strconv.Itoa(ss.Port))
	if timeout == 0 {
		timeout = 15 * time.Second
	}
	if len(eff.Hops) > 0 {
		if eff.Onward != "" {
			return nil, "", fmt.Errorf("the jump host %s goes on with a command; %s needs TCP forwarding on it", eff.OnwardVia, what)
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
		a.tabLog(t, "%s to %s through %s (encrypted up to the jump host)", what, addr, last.Label())
		return tun, "through jump host " + last.Host, nil
	}
	if dial := a.proxyDial(eff); dial != nil {
		a.tabLog(t, "connecting to %s (%s) %s…", addr, what, proxyText(eff))
		nc, err := dial(ctx, addr, timeout)
		return nc, "through a proxy", err
	}
	a.tabLog(t, "connecting to %s (%s)…", addr, what)
	d := net.Dialer{Timeout: timeout}
	nc, err := d.DialContext(ctx, "tcp", addr)
	return nc, "", err
}

// runDesktop is the life of a desktop tab once it is logged in.
func (a *App) runDesktop(ctx context.Context, t *tab, node *store.Node, v *desktopConn, summary string, run func() error) {
	ss := node.Session
	t.mu.Lock()
	t.conn = v
	t.state = "connected"
	t.mu.Unlock()
	w, h := v.s.Size()
	a.emit("tab:status", TabStatus{TabID: t.id, State: "connected", Summary: summary})
	applog.Infof("session %s (%s %s:%d): connected, %dx%d", node.Name, ss.Protocol, ss.Host, ss.Port, w, h)
	a.rememberTeamTarget(t)
	v.changed([]image.Rectangle{image.Rect(0, 0, w, h)}, true)
	go a.sendFrames(t, v)

	err := run()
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

// desktopOf returns the desktop connection of a tab.
func (a *App) desktopOf(tabID string) (*desktopConn, error) {
	t, err := a.getTab(tabID)
	if err != nil {
		return nil, err
	}
	t.mu.Lock()
	c := t.conn
	t.mu.Unlock()
	v, ok := c.(*desktopConn)
	if !ok {
		return nil, errors.New("not a connected desktop session")
	}
	return v, nil
}

// DesktopPointer moves the mouse of a desktop tab; buttons: 1 left,
// 2 middle, 4 right, 8 and 16 the wheel.
func (a *App) DesktopPointer(tabID string, x, y, buttons int) error {
	v, err := a.desktopOf(tabID)
	if err != nil || v.viewOnly {
		return err
	}
	return v.s.Pointer(x, y, buttons)
}

// DesktopKey presses (down) or releases a key: its KeyboardEvent.code and
// its X11 keysym (VNC uses the keysym, RDP the code).
func (a *App) DesktopKey(tabID, code string, keysym uint32, down bool) error {
	v, err := a.desktopOf(tabID)
	if err != nil || v.viewOnly {
		return err
	}
	return v.s.Key(code, keysym, down)
}

// DesktopSync sets the lock keys of the remote desktop (1 Scroll Lock,
// 2 Num Lock, 4 Caps Lock) to match this computer's.
func (a *App) DesktopSync(tabID string, locks int) error {
	v, err := a.desktopOf(tabID)
	if err != nil || v.viewOnly {
		return err
	}
	return v.s.Sync(locks)
}

// DesktopClipboard puts text on the clipboard of the remote desktop.
func (a *App) DesktopClipboard(tabID, text string) error {
	v, err := a.desktopOf(tabID)
	if err != nil || v.viewOnly {
		return err
	}
	return v.s.Clipboard(text)
}

// DesktopDrawn says the UI has drawn the last picture.
func (a *App) DesktopDrawn(tabID string) {
	if v, err := a.desktopOf(tabID); err == nil {
		v.drawn()
	}
}

// DesktopRefresh sends the whole screen again.
func (a *App) DesktopRefresh(tabID string) error {
	v, err := a.desktopOf(tabID)
	if err != nil {
		return err
	}
	w, h := v.s.Size()
	v.changed([]image.Rectangle{image.Rect(0, 0, w, h)}, true)
	return v.s.Refresh()
}

// ---- Trusted RDP certificates ----

// certStore keeps the TLS certificates of RDP servers that were trusted,
// as "host:port SHA256:…" lines in known_certificates.
type certStore struct {
	mu   sync.Mutex
	path string
}

func certFingerprint(c *x509.Certificate) string {
	h := sha256.Sum256(c.Raw)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(h[:])
}

func (s *certStore) lookup(host string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := os.Open(s.path)
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if h, fp, ok := strings.Cut(strings.TrimSpace(sc.Text()), " "); ok && h == host {
			return strings.TrimSpace(fp)
		}
	}
	return ""
}

func (s *certStore) trust(host, fp string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var lines []string
	if b, err := os.ReadFile(s.path); err == nil {
		for _, l := range strings.Split(string(b), "\n") {
			if h, _, ok := strings.Cut(strings.TrimSpace(l), " "); ok && h != host {
				lines = append(lines, strings.TrimSpace(l))
			}
		}
	}
	lines = append(lines, host+" "+fp)
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(s.path, []byte(strings.Join(lines, "\n")+"\n"), 0o600)
}

// checkCertificate trusts an RDP server's certificate on first use, and
// asks again when it changes.
func (a *App) checkCertificate(ctx context.Context, t *tab, node *store.Node, cert *x509.Certificate) error {
	ss := node.Session
	host := net.JoinHostPort(ss.Host, strconv.Itoa(ss.Port))
	fp := certFingerprint(cert)
	known := a.certs().lookup(host)
	if known == fp {
		return nil
	}
	server := strings.ToUpper(string(ss.Protocol)) + " server" // RDP, VNC (VeNCrypt)
	info := sshconn.HostKeyInfo{Host: host, KeyType: "TLS certificate of the " + server + " (" + cert.Subject.CommonName + ")", Fingerprint: fp, Changed: known != ""}
	if known != "" {
		info.KnownKeys, info.KnownSources = []string{known}, []string{"known_certificates"}
	}
	ok, err := tabPrompter{a, t.id, node.Name}.HostKey(ctx, info)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("the " + server + "'s certificate was not accepted")
	}
	return a.certs().trust(host, fp)
}

func (a *App) certs() *certStore {
	a.tabsMu.Lock()
	defer a.tabsMu.Unlock()
	p := filepath.Join(a.dataDir, "known_certificates")
	if a.certStore == nil || a.certStore.path != p {
		a.certStore = &certStore{path: p}
	}
	return a.certStore
}

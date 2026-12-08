// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package core

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"image"
	"time"

	"github.com/yacm-app/yacm/internal/rfb"
	"github.com/yacm-app/yacm/internal/sshconn"
	"github.com/yacm-app/yacm/internal/store"
)

// vncScreen is a VNC connection as a desktop tab sees it.
type vncScreen struct{ *rfb.Client }

func (v vncScreen) Key(_ string, keysym uint32, down bool) error {
	if keysym == 0 {
		return nil
	}
	return v.Client.Key(keysym, down)
}

// Type types text: each character as a key press and release.
func (v vncScreen) Type(text string) error {
	for _, r := range text {
		k := keysymOf(r)
		if err := v.Client.Key(k, true); err != nil {
			return err
		}
		if err := v.Client.Key(k, false); err != nil {
			return err
		}
	}
	return nil
}

func (v vncScreen) Pointer(x, y, buttons int) error {
	return v.Client.Pointer(x, y, uint8(buttons&0xff))
}
func (v vncScreen) Clipboard(text string) error { return v.CutText(text) }
func (v vncScreen) Sync(int) error              { return nil }
func (v vncScreen) Refresh() error              { return v.Request(false) }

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
	noTLS := false // the server has VeNCrypt only with anonymous TLS
	for try := 0; ; try++ {
		nc, via, err := a.dialDesktop(ctx, t, node, eff, timeout, "VNC")
		if err != nil {
			return nil, "", err
		}
		asked := false
		var save bool
		creds := func(ctx context.Context, needUser bool) (string, string, error) {
			if needUser && user == "" {
				u, _, err := p.Secret(ctx, sshconn.SecretRequest{Kind: "username", Title: "User name", Message: fmt.Sprintf("User on %s", ss.Host)})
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
		c, err := rfb.Connect(hctx, nc, rfb.Config{Credentials: creds, Exclusive: opts.Exclusive, NoVeNCrypt: noTLS,
			Certificate: func(cert *x509.Certificate) error { return a.checkCertificate(ctx, t, node, cert) }})
		cancel()
		if errors.Is(err, rfb.ErrAnonTLS) && !noTLS {
			nc.Close()
			a.tabLog(t, "%v; connecting again without it", err)
			noTLS = true
			try--
			continue
		}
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
	v := newDesktopConn(vncScreen{c}, ss.VNC != nil && ss.VNC.ViewOnly)
	c.OnUpdate = func(r []image.Rectangle) { v.changed(r, false) }
	c.OnResize = func(int, int) { v.changed(nil, true) }
	c.OnCutText = func(s string) { a.emit("desktop:clipboard", map[string]string{"tabId": t.id, "text": s}) }
	c.OnBell = func() { a.emit("desktop:bell", map[string]string{"tabId": t.id}) }
	summary := fmt.Sprintf("VNC %s · %s", c.Version, c.Auth)
	if !c.TLS && (c.Auth == "VNC password" || c.Auth == "no password") {
		summary += " · no encryption"
	}
	if via != "" {
		summary += " · " + via
	}
	if c.Name != "" {
		a.tabLog(t, "desktop: %s", c.Name)
	}
	a.runDesktop(ctx, t, node, v, summary, c.Run)
}

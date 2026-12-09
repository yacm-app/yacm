// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package core

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"image"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/yacm-app/yacm/internal/rdp"
	"github.com/yacm-app/yacm/internal/sshconn"
	"github.com/yacm-app/yacm/internal/store"
)

// rdpScreen is an RDP connection as a desktop tab sees it.
type rdpScreen struct{ *rdp.Client }

func (r rdpScreen) Key(code string, keysym uint32, down bool) error {
	ok, err := r.Client.Key(code, down)
	if ok || err != nil || !down {
		return err
	}
	// A key without a scan code YACM knows: type its character.
	switch {
	case keysym&0xff000000 == 0x01000000:
		return r.Client.Type(string(rune(keysym & 0xffffff)))
	case keysym >= 0x20 && keysym <= 0xff:
		return r.Client.Type(string(rune(keysym)))
	}
	return nil
}

// rdpSize is the desktop size: the session's setting or the tab's.
func rdpSize(o *store.RDPOptions, w, h int) (int, int) {
	if o != nil && o.Size != "" {
		if a, b, ok := strings.Cut(o.Size, "x"); ok {
			x, _ := strconv.Atoi(a)
			y, _ := strconv.Atoi(b)
			if x >= 200 && y >= 200 && x <= 8192 && y <= 8192 {
				return x, y
			}
		}
	}
	return w, h
}

func clientName() string {
	n, _ := os.Hostname()
	if i := strings.IndexByte(n, '.'); i > 0 {
		n = n[:i]
	}
	if n == "" {
		n = "YACM"
	}
	return n
}

// entraHelp is how a Microsoft Entra ID account logs in from here.
const entraHelp = "Windows takes its password with Network Level Authentication only from computers joined to the same organization. " +
	"Set Sign-in to Windows login screen (Edit session > RDP), turn off NLA on the host, and log in there as AzureAD\\user@domain."

// errEntraNLA: NLA cannot take the password of an Entra ID account (no
// PKU2U from a computer outside the tenant), so YACM does not try.
var errEntraNLA = errors.New("the RDP server wants Network Level Authentication, which cannot take the password of a Microsoft Entra ID account from this computer. " + entraHelp)

// connectRDP connects and logs in; a refused password is asked again.
func (a *App) connectRDP(ctx context.Context, t *tab, node *store.Node, eff *store.Effective, timeout time.Duration) (*rdp.Client, string, error) {
	ss := node.Session
	opts := store.RDPOptions{}
	if ss.RDP != nil {
		opts = *ss.RDP
	}
	p := tabPrompter{a, t.id, node.Name}
	pass := a.secret(eff.PasswordKey)
	user := eff.User
	key := a.savableKey(node, eff.PasswordKey)
	t.mu.Lock()
	w, h := rdpSize(&opts, t.width, t.height)
	t.mu.Unlock()
	for try := 0; ; try++ {
		nc, via, err := a.dialDesktop(ctx, t, node, eff, timeout, "RDP")
		if err != nil {
			return nil, "", err
		}
		asked, save := false, false
		creds := func(ctx context.Context, nla bool) (string, string, error) {
			if !nla {
				// Without NLA an empty password brings the login screen.
				return user, pass, nil
			}
			if rdp.EntraUser(user) {
				return "", "", errEntraNLA
			}
			if user == "" {
				u, _, err := p.Secret(ctx, sshconn.SecretRequest{Kind: "username", Title: "User name", Message: fmt.Sprintf("Windows user on %s (DOMAIN\\user or user@domain)", ss.Host)})
				if err != nil {
					return "", "", err
				}
				user = u
				if k := userKey(node, -1); k != "" {
					_ = a.saveUser(k, u)
				}
			}
			if pass == "" || try > 0 {
				v, s, err := p.Secret(ctx, sshconn.SecretRequest{Kind: "password", Title: "Password", Message: fmt.Sprintf("Password of %s on %s", user, ss.Host), Retry: try > 0, CanSave: key != ""})
				if err != nil {
					return "", "", err
				}
				pass, save, asked = v, s, true
			}
			return user, pass, nil
		}
		hctx, cancel := context.WithTimeout(ctx, 3*time.Minute) // time to check a certificate and type a password
		c, err := rdp.Connect(hctx, nc, rdp.Config{
			Width: w, Height: h, KeyboardLayout: uint32(opts.KeyboardLayout),
			ClientName: clientName(), Clipboard: !opts.NoClipboard,
			Certificate: func(cert *x509.Certificate) error { return a.checkCertificate(hctx, t, node, cert) },
			Credentials: creds,
			LogonScreen: opts.SignIn == "logon",
		})
		cancel()
		if err == nil {
			if asked && save && key != "" {
				_ = a.vault.Set(key, pass)
			}
			return c, via, nil
		}
		nc.Close()
		if errors.Is(err, rdp.ErrAuth) && try >= 2 && strings.Contains(user, "@") {
			err = fmt.Errorf("%w. If %s is a Microsoft Entra ID account: %s", err, user, entraHelp)
		}
		if !errors.Is(err, rdp.ErrAuth) || try >= 2 || ctx.Err() != nil {
			return nil, "", err
		}
		a.tabLog(t, "%v", err)
	}
}

// runRDP is the life of an RDP tab after the local commands.
func (a *App) runRDP(ctx context.Context, t *tab, node *store.Node, eff *store.Effective) {
	ss := node.Session
	c, via, err := a.connectRDP(ctx, t, node, eff, time.Duration(ss.ConnectTimeout)*time.Second)
	if err != nil {
		if ctx.Err() != nil {
			a.setState(t, "closed", "cancelled")
		} else {
			a.setState(t, "error", err.Error())
		}
		a.afterCommands(t)
		return
	}
	v := newDesktopConn(rdpScreen{c}, false)
	c.OnUpdate = func(r []image.Rectangle) { v.changed(r, false) }
	c.OnResize = func(int, int) { v.changed(nil, true) }
	c.OnClipboard = func(s string) { a.emit("desktop:clipboard", map[string]string{"tabId": t.id, "text": s}) }
	c.OnCursor = func(cur *rdp.Cursor) {
		dc := DesktopCursor{TabID: t.id}
		switch {
		case cur == nil:
		case cur.Image == nil:
			dc.Hidden = true
		default:
			dc.PNG, dc.X, dc.Y = encodePNG(cur.Image), cur.HotX, cur.HotY
		}
		a.emit("desktop:cursor", dc)
	}
	login := "Network Level Authentication"
	if c.Protocol != "NLA" {
		login = "TLS, Windows login screen"
	}
	summary := fmt.Sprintf("RDP %s · %s · TLS", c.Version, login)
	if !c.HasClipboard() && (ss.RDP == nil || !ss.RDP.NoClipboard) {
		summary += " · no clipboard"
	}
	if via != "" {
		summary += " · " + via
	}
	a.runDesktop(ctx, t, node, v, summary, c.Run)
}

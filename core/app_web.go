// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package core

// Web sessions: the web page of a device (a firewall, iDRAC, a controller)
// in a tab, shown by the system's web engine over the tab's area
// (internal/webview, Linux for now). Each session keeps its own cookies in
// web/<session> of the local data folder. Through jump hosts, the page goes
// through a SOCKS proxy on 127.0.0.1 that YACM runs over the last jump host.

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/yacm-app/yacm/internal/applog"
	"github.com/yacm-app/yacm/internal/sshconn"
	"github.com/yacm-app/yacm/internal/store"
	"github.com/yacm-app/yacm/internal/tunnel"
	"github.com/yacm-app/yacm/internal/webview"
)

// webURL is the address a web session opens.
func webURL(ss *store.Session) string {
	scheme, path := "https", ""
	if o := ss.Web; o != nil {
		if o.Scheme == "http" {
			scheme = "http"
		}
		path = o.Path
	}
	host := strings.TrimSpace(ss.Host)
	// A whole address in Host (typed, pasted or imported):
	// "https://fw.example:8443/ui" or "fw.example/ui".
	if strings.Contains(host, "/") {
		raw := host
		if !strings.Contains(raw, "://") {
			raw = scheme + "://" + raw
		}
		if u, err := url.Parse(raw); err == nil && u.Hostname() != "" && (u.Scheme == "http" || u.Scheme == "https") {
			if p := ss.Port; u.Port() == "" && p != 0 && !((u.Scheme == "https" && p == 443) || (u.Scheme == "http" && p == 80)) {
				u.Host = net.JoinHostPort(u.Hostname(), strconv.Itoa(p))
			}
			if (u.Path == "" || u.Path == "/") && u.RawQuery == "" && path != "" {
				u.Path = ""
				if !strings.HasPrefix(path, "/") {
					path = "/" + path
				}
				return u.String() + path
			}
			return u.String()
		}
	}
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		host = "[" + host + "]"
	}
	if p := ss.Port; p != 0 && !((scheme == "https" && p == 443) || (scheme == "http" && p == 80)) {
		host += ":" + strconv.Itoa(p)
	}
	if path != "" && !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return (&url.URL{Scheme: scheme, Host: host}).String() + path
}

// webConn stands for the view in the tab, so closing the tab closes it.
type webConn struct {
	id     string
	closed chan struct{}
	stop   func()
}

func (w *webConn) Read([]byte) (int, error)    { <-w.closed; return 0, net.ErrClosed }
func (w *webConn) Write(p []byte) (int, error) { return len(p), nil }
func (w *webConn) Resize(int, int) error       { return nil }
func (w *webConn) SendBreak() error            { return nil }
func (w *webConn) Close() error {
	select {
	case <-w.closed:
	default:
		close(w.closed)
		webview.Close(w.id)
		if w.stop != nil {
			w.stop()
		}
	}
	return nil
}

// WebState is what the tab's toolbar shows.
type WebState struct {
	TabID   string `json:"tabId"`
	URI     string `json:"uri"`
	Title   string `json:"title"`
	Loading bool   `json:"loading"`
	Back    bool   `json:"back"`
	Forward bool   `json:"forward"`
}

// runWeb is the life of a web tab after the local commands.
func (a *App) runWeb(ctx context.Context, t *tab, node *store.Node, eff *store.Effective) {
	ss := node.Session
	fail := func(err error) {
		a.setState(t, "error", err.Error())
		a.afterCommands(t)
	}
	if !webview.Available {
		// Windows and macOS: the system browser opens the page.
		msg := "opened in your browser (web pages open in a tab on Linux for now)"
		if len(eff.Hops) > 0 {
			msg = "opened in your browser, without the jump hosts (web pages open in a tab on Linux for now)"
		}
		if err := openInBrowser(webURL(ss)); err != nil {
			fail(err)
			return
		}
		a.setState(t, "closed", msg)
		a.afterCommands(t)
		return
	}
	target := webURL(ss)
	proxy, via := "", ""
	var stop func()
	if len(eff.Hops) > 0 {
		if eff.Onward != "" {
			fail(fmt.Errorf("the jump host %s goes on with a command; web pages need TCP forwarding on it", eff.OnwardVia))
			return
		}
		timeout := time.Duration(ss.ConnectTimeout) * time.Second
		if timeout == 0 {
			timeout = 15 * time.Second
		}
		j, err := sshconn.ConnectJumps(ctx, sshconn.Config{
			Hops: a.jumpHops(t, node, eff), Profile: store.AlgoSecure, ConnectTimeout: timeout,
			KnownHosts: a.kh, Prompter: tabPrompter{a, t.id, node.Name},
			SaveSecret: func(name, v string) error { return a.vault.Set(name, v) },
			SaveUser:   a.saveUser,
			Status:     func(m string) { a.tabLog(t, "%s", m) },
			Dial:       a.proxyDial(eff),
		})
		if err != nil {
			fail(err)
			return
		}
		tun, err := tunnel.Start(j.Client(), tunnel.Spec{ID: "web-" + t.id, Type: tunnel.Dynamic, Bind: "127.0.0.1"}, nil)
		if err != nil {
			j.Close()
			fail(err)
			return
		}
		proxy, via = "socks5://"+tun.Addr(), "through jump host "+j.Last()
		stop = func() { tun.Close(); j.Close() }
		a.tabLog(t, "the page goes through %s (encrypted up to the jump host)", j.Last())
	} else if p := eff.Proxy; p != nil {
		scheme := "http"
		if strings.HasPrefix(strings.ToLower(p.Type), "socks") {
			scheme = "socks5"
		}
		proxy, via = scheme+"://"+net.JoinHostPort(p.Host, strconv.Itoa(p.Port)), "through a proxy"
		a.tabLog(t, "connecting %s", proxyText(eff))
	}

	dir := a.loc.Default
	if dir == "" {
		dir = a.dataDir
	}
	w := &webConn{id: t.id, closed: make(chan struct{}), stop: stop}
	user, passKey := eff.User, eff.PasswordKey
	cfg := webview.Config{
		URL:     target,
		DataDir: filepath.Join(dir, "web", node.ID),
		Proxy:   proxy,
		Events:  func(e webview.Event) { go a.webEvent(ctx, t, node, e) },
		Auth: func(host string, isProxy, retry bool) (string, string, bool) {
			if retry {
				return "", "", false
			}
			if isProxy {
				if p := eff.Proxy; p != nil && p.User != "" {
					return p.User, a.secret(p.PasswordKey), true
				}
				return "", "", false
			}
			pass := a.secret(passKey)
			if user == "" || pass == "" {
				return "", "", false
			}
			return user, pass, true
		},
	}
	if err := webview.Open(t.id, cfg); err != nil {
		if stop != nil {
			stop()
		}
		fail(err)
		return
	}
	t.mu.Lock()
	t.conn = w
	t.state = "connected"
	t.mu.Unlock()
	summary := target
	if via != "" {
		summary += " · " + via
	}
	a.emit("tab:status", TabStatus{TabID: t.id, State: "connected", Summary: summary})
	applog.Infof("session %s (web %s): opened", node.Name, target)
	a.rememberTeamTarget(t)

	select {
	case <-ctx.Done():
	case <-w.closed:
	}
	a.closeConn(t, true)
	w.Close()
	a.setState(t, "closed", "closed")
	a.afterCommands(t)
}

func (a *App) webEvent(ctx context.Context, t *tab, node *store.Node, e webview.Event) {
	switch e.Kind {
	case webview.EventState:
		a.emit("web:state", WebState{TabID: t.id, URI: e.URI, Title: e.Title, Loading: e.Loading, Back: e.Back, Forward: e.Forward})
	case webview.EventError:
		a.tabLog(t, "%s: %s", e.URI, e.Error)
		a.emit("web:error", map[string]string{"tabId": t.id, "uri": e.URI, "error": e.Error})
	case webview.EventGone:
		a.tabLog(t, "the page's web process ended")
		t.mu.Lock()
		c := t.conn
		t.mu.Unlock()
		if c != nil {
			c.Close()
		}
	case webview.EventTLS:
		block, _ := pem.Decode([]byte(e.CertPEM))
		if block == nil {
			a.tabLog(t, "%s: the certificate is not trusted and could not be read", e.Host)
			return
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			a.tabLog(t, "%s: %v", e.Host, err)
			return
		}
		key := "web:" + e.Host // no spaces: the file is "host fingerprint" per line
		fp := certFingerprint(cert)
		known := a.certs().lookup(key)
		if known != fp {
			info := sshconn.HostKeyInfo{Host: e.Host, KeyType: "TLS certificate of the web page (" + cert.Subject.CommonName + ")", Fingerprint: fp, Changed: known != ""}
			if known != "" {
				info.KnownKeys, info.KnownSources = []string{known}, []string{"known_certificates"}
			}
			ok, err := tabPrompter{a, t.id, node.Name}.HostKey(ctx, info)
			if err != nil || !ok {
				a.tabLog(t, "%s: the certificate was not accepted", e.Host)
				a.emit("web:error", map[string]string{"tabId": t.id, "uri": e.URI, "error": "the certificate of " + e.Host + " was not accepted"})
				return
			}
			if err := a.certs().trust(key, fp); err != nil {
				a.tabLog(t, "keeping the certificate: %v", err)
			}
		}
		webview.AllowCertificate(t.id, e.Host, e.CertPEM, e.URI)
	}
}

// webTab returns a web tab's id when it is open.
func (a *App) webTab(tabID string) error {
	t, err := a.getTab(tabID)
	if err != nil {
		return err
	}
	t.mu.Lock()
	_, ok := t.conn.(*webConn)
	t.mu.Unlock()
	if !ok {
		return errors.New("not an open web page")
	}
	return nil
}

// WebPlace puts a web tab's page over x, y, w, h of the window (CSS
// pixels), or hides it.
func (a *App) WebPlace(tabID string, x, y, w, h int, visible bool) error {
	if err := a.webTab(tabID); err != nil {
		return err
	}
	webview.Place(tabID, x, y, w, h, visible)
	return nil
}

// WebNavigate: "back", "forward", "reload", "stop", "home", "focus".
func (a *App) WebNavigate(tabID, action string) error {
	if err := a.webTab(tabID); err != nil {
		return err
	}
	switch action {
	case "back", "forward", "reload", "stop", "focus":
		webview.Navigate(tabID, action, "")
	case "home":
		t, _ := a.getTab(tabID)
		webview.Navigate(tabID, "load", webURL(t.node.Session))
	default:
		return fmt.Errorf("unknown action %q", action)
	}
	return nil
}

// fillScript fills the first visible password field of the page and the
// user name field before it, as typing would; it does not submit.
const fillScript = `(function(u, p) {
  const vis = e => e.offsetParent !== null && !e.disabled && !e.readOnly;
  const set = (e, v) => {
    const proto = Object.getPrototypeOf(e);
    const d = Object.getOwnPropertyDescriptor(proto, 'value');
    if (d && d.set) d.set.call(e, v); else e.value = v;
    e.dispatchEvent(new Event('input', { bubbles: true }));
    e.dispatchEvent(new Event('change', { bubbles: true }));
  };
  const docs = [document];
  for (const f of document.querySelectorAll('iframe')) { try { if (f.contentDocument) docs.push(f.contentDocument); } catch (e) {} }
  for (const d of docs) {
    const pw = [...d.querySelectorAll('input[type=password]')].find(vis);
    if (!pw) continue;
    const scope = pw.form || d;
    const fields = [...scope.querySelectorAll('input')].filter(vis);
    const i = fields.indexOf(pw);
    const name = fields.slice(0, i).reverse().find(e => /^(text|email|tel|)$/.test(e.type));
    if (name && u) set(name, u);
    set(pw, p);
    pw.focus();
    return true;
  }
  return false;
})(%s, %s)`

// WebFill types the session's user name and password into the login form
// of the page (it does not submit it).
func (a *App) WebFill(tabID string) error {
	if err := a.webTab(tabID); err != nil {
		return err
	}
	t, _ := a.getTab(tabID)
	eff, err := a.store.Effective(t.node)
	if err != nil {
		return err
	}
	pass := a.secret(eff.PasswordKey)
	if pass == "" {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		key := a.savableKey(t.node, eff.PasswordKey)
		v, save, err := tabPrompter{a, t.id, t.node.Name}.Secret(ctx, sshconn.SecretRequest{Kind: "password", Title: "Password", Message: "Password for the web page of " + t.node.Name, CanSave: key != ""})
		if err != nil {
			return err
		}
		if save && key != "" {
			_ = a.vault.Set(key, v)
		}
		pass = v
	}
	u, _ := json.Marshal(eff.User)
	p, _ := json.Marshal(pass)
	webview.Eval(tabID, fmt.Sprintf(fillScript, u, p))
	return nil
}

// WebOpenBrowser opens a web address in the system browser: the page a
// web tab shows (uri), or else the address of the session.
func (a *App) WebOpenBrowser(nodeID, uri string) error {
	if uri == "" {
		var err error
		if uri, err = a.WebURL(nodeID); err != nil {
			return err
		}
	}
	return openInBrowser(uri)
}

// WebURL is the address a web session opens (for Open in browser).
func (a *App) WebURL(nodeID string) (string, error) {
	n, err := a.store.Get(nodeID)
	if err != nil {
		return "", err
	}
	if n.Session == nil || n.Session.Protocol != store.ProtoWeb {
		return "", errors.New("not a web session")
	}
	return webURL(n.Session), nil
}

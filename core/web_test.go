// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package core

import (
	"testing"

	"github.com/yacm-app/yacm/internal/store"
)

func TestWebURL(t *testing.T) {
	for _, c := range []struct {
		ss   store.Session
		want string
	}{
		{store.Session{Host: "10.0.0.1", Port: 443}, "https://10.0.0.1"},
		{store.Session{Host: "10.0.0.1", Port: 8443, Web: &store.WebOptions{Path: "login"}}, "https://10.0.0.1:8443/login"},
		{store.Session{Host: "fw.example.net", Port: 80, Web: &store.WebOptions{Scheme: "http", Path: "/webfig/"}}, "http://fw.example.net/webfig/"},
		{store.Session{Host: "fe80::1", Port: 443}, "https://[fe80::1]"},
		{store.Session{Host: "10.0.0.1"}, "https://10.0.0.1"},
		// A whole address in Host.
		{store.Session{Host: "https://fw.example.net/ui/login", Port: 443}, "https://fw.example.net/ui/login"},
		{store.Session{Host: "http://10.0.0.1:8080/", Port: 443}, "http://10.0.0.1:8080/"},
		{store.Session{Host: "https://fw.example.net/", Port: 8443, Web: &store.WebOptions{Path: "webfig"}}, "https://fw.example.net:8443/webfig"},
		{store.Session{Host: "fw.example.net/ui?x=1", Port: 443}, "https://fw.example.net/ui?x=1"},
		{store.Session{Host: "https://[fe80::1]/a", Port: 4443}, "https://[fe80::1]:4443/a"},
	} {
		if got := webURL(&c.ss); got != c.want {
			t.Errorf("%+v: %q, want %q", c.ss, got, c.want)
		}
	}
}

func TestWebSessionStore(t *testing.T) {
	a := newTestApp(t)
	n, err := a.store.Upsert(&store.Node{Name: "fw", Session: &store.Session{Protocol: store.ProtoWeb, Host: "10.0.0.1", Port: 443, Web: &store.WebOptions{Scheme: "ftp"}}})
	if err == nil {
		t.Fatalf("ftp accepted: %+v", n)
	}
	n, err = a.store.Upsert(&store.Node{Name: "fw", Session: &store.Session{Protocol: store.ProtoWeb, Host: "10.0.0.1", Port: 443,
		Web: &store.WebOptions{Path: "/ui"}, Tunnels: []store.Tunnel{{ID: "t", Type: "local", Port: 1, Host: "x", HostPort: 1}}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(n.Session.Tunnels) != 0 || n.Session.Web.Path != "/ui" || !store.KnownProtocol(store.ProtoWeb) {
		t.Fatalf("saved %+v", n.Session)
	}
	// Other types drop the web settings.
	n.Session.Protocol = store.ProtoSSH
	n, err = a.store.Upsert(n)
	if err != nil || n.Session.Web != nil {
		t.Fatalf("ssh kept web settings: %v %+v", err, n.Session.Web)
	}
}

func TestOpenInBrowserTakesWebAddressesOnly(t *testing.T) {
	for _, u := range []string{"ftp://10.0.0.1/", "javascript:alert(1)", "file:///etc/passwd", "https://", "10.0.0.1"} {
		if err := openInBrowser(u); err == nil {
			t.Errorf("%q opened", u)
		}
	}
}

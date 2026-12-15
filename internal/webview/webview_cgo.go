// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

//go:build (linux && desktop && webkit2_41 && cgo) || (darwin && desktop && cgo)

package webview

// The native side is webview_gtk.c (WebKitGTK) on Linux and
// webview_darwin.m (WKWebView) on macOS, with the same C functions.

/*
#cgo linux pkg-config: gtk+-3.0 webkit2gtk-4.1
#cgo darwin CFLAGS: -x objective-c -fobjc-arc
#cgo darwin LDFLAGS: -framework Cocoa -framework WebKit -framework Network -framework Security
#include <stdlib.h>
#include "webview_native.h"
*/
import "C"

import (
	"sync"
	"unsafe"
)

// Available says whether web pages open in YACM's window here.
const Available = true

var (
	mu      sync.Mutex
	configs = map[string]Config{}
)

func cs(s string) *C.char { return C.CString(s) }

// Open creates a hidden view and starts loading c.URL.
func Open(id string, c Config) error {
	mu.Lock()
	configs[id] = c
	mu.Unlock()
	a, b, d, e := cs(id), cs(c.URL), cs(c.DataDir), cs(c.Proxy)
	defer free(a, b, d, e)
	C.yacm_web_open(a, b, d, e)
	return nil
}

func free(p ...*C.char) {
	for _, x := range p {
		C.free(unsafe.Pointer(x))
	}
}

func b2i(b bool) C.int {
	if b {
		return 1
	}
	return 0
}

// Place moves a view to x, y with the size w×h (in the window's points)
// and shows or hides it.
func Place(id string, x, y, w, h int, visible bool) {
	a := cs(id)
	defer free(a)
	C.yacm_web_place(a, C.int(x), C.int(y), C.int(w), C.int(h), b2i(visible))
}

// Navigate acts on a view: "back", "forward", "reload", "stop", "focus",
// or "load" with uri.
func Navigate(id, action, uri string) {
	a, b, c := cs(id), cs(action), cs(uri)
	defer free(a, b, c)
	C.yacm_web_navigate(a, b, c)
}

// Eval runs JavaScript in the page.
func Eval(id, script string) {
	a, b := cs(id), cs(script)
	defer free(a, b)
	C.yacm_web_eval(a, b)
}

// AllowCertificate trusts a certificate (PEM) for host in the view and
// loads uri again.
func AllowCertificate(id, host, pem, uri string) {
	a, b, c, d := cs(id), cs(host), cs(pem), cs(uri)
	defer free(a, b, c, d)
	C.yacm_web_allow(a, b, c, d)
}

// Close destroys a view.
func Close(id string) {
	mu.Lock()
	delete(configs, id)
	mu.Unlock()
	a := cs(id)
	defer free(a)
	C.yacm_web_close(a)
}

func cfgOf(id *C.char) (Config, bool) {
	mu.Lock()
	defer mu.Unlock()
	c, ok := configs[C.GoString(id)]
	return c, ok
}

func send(id *C.char, e Event) {
	if c, ok := cfgOf(id); ok && c.Events != nil {
		c.Events(e)
	}
}

//export goWebState
func goWebState(id, uri, title *C.char, loading, back, forward C.int) {
	send(id, Event{Kind: EventState, URI: C.GoString(uri), Title: C.GoString(title), Loading: loading != 0, Back: back != 0, Forward: forward != 0})
}

//export goWebTLS
func goWebTLS(id, uri, host, pem *C.char) {
	send(id, Event{Kind: EventTLS, URI: C.GoString(uri), Host: C.GoString(host), CertPEM: C.GoString(pem)})
}

//export goWebError
func goWebError(id, uri, msg *C.char) {
	send(id, Event{Kind: EventError, URI: C.GoString(uri), Error: C.GoString(msg)})
}

//export goWebGone
func goWebGone(id *C.char) { send(id, Event{Kind: EventGone}) }

//export goWebAuth
func goWebAuth(id, host *C.char, proxy, retry C.int, user, pass **C.char) C.int {
	c, ok := cfgOf(id)
	if !ok || c.Auth == nil {
		return 0
	}
	u, p, ok := c.Auth(C.GoString(host), proxy != 0, retry != 0)
	if !ok {
		return 0
	}
	*user, *pass = C.CString(u), C.CString(p)
	return 1
}

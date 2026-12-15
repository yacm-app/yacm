// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

// Package webview shows web pages of devices in YACM's window: a browser
// view of the system's web engine placed over the area of a tab: WebKitGTK
// on Linux, WebView2 on Windows, WKWebView on macOS. Elsewhere (and in
// builds without the desktop tag) Available is false.
//
// Each view has its own web context: its cookies and storage live in its
// own folder (one per session), and it can go through a proxy.
package webview

// Config describes a new view.
type Config struct {
	URL     string
	DataDir string // cookies, storage and cache of this view
	Proxy   string // "socks5://127.0.0.1:1080", "http://proxy:3128"; "" direct
	// Events receives what happens in the view (on the GUI thread: do not
	// block).
	Events func(Event)
	// Auth answers an HTTP login (or the proxy's): ok false shows the web
	// engine's own dialog. It runs on the GUI thread: answer from memory.
	Auth func(host string, proxy, retry bool) (user, pass string, ok bool)
}

// Event kinds.
const (
	EventState = "state" // URI, Title, Loading, Back, Forward
	EventTLS   = "tls"   // Host, CertPEM, URI: the certificate is not trusted
	EventError = "error" // URI, Error: the page did not load
	EventGone  = "gone"  // the web process ended
)

// Event is something that happened in a view.
type Event struct {
	Kind          string
	URI, Title    string
	Loading       bool
	Back, Forward bool
	Host, CertPEM string
	Error         string
}

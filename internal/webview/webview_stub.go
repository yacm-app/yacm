// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

//go:build !(linux && desktop && webkit2_41 && cgo) && !(windows && desktop) && !(darwin && desktop && cgo)

package webview

import "errors"

// Available says whether web pages open in YACM's window here.
const Available = false

var errNo = errors.New("web pages open in the browser in this build")

// Open creates a hidden view.
func Open(id string, c Config) error { return errNo }

// Place moves a view to x, y with the size w×h (in the window's points)
// and shows or hides it.
func Place(id string, x, y, w, h int, visible bool) {}

// Navigate acts on a view: "back", "forward", "reload", "stop", or "load"
// with uri.
func Navigate(id, action, uri string) {}

// Eval runs JavaScript in the page.
func Eval(id, script string) {}

// AllowCertificate trusts a certificate (PEM) for host in the view and
// loads uri again.
func AllowCertificate(id, host, pem, uri string) {}

// Close destroys a view.
func Close(id string) {}

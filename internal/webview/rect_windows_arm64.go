// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

//go:build windows && desktop && arm64

package webview

import "unsafe"

// putBounds sets ICoreWebView2Controller.Bounds. On ARM64 a 16-byte RECT
// goes by value, in two registers.
func putBounds(c *iunknown, r rect) {
	w := *(*[2]uintptr)(unsafe.Pointer(&r))
	c.call(6, w[0], w[1])
}

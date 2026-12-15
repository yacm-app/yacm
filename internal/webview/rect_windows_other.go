// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

//go:build windows && desktop && !arm64

package webview

import "unsafe"

// putBounds sets ICoreWebView2Controller.Bounds. On x64 a 16-byte RECT
// goes by reference.
func putBounds(c *iunknown, r rect) {
	c.call(6, uintptr(unsafe.Pointer(&r)))
}

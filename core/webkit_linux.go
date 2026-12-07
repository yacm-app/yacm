// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

//go:build linux

package core

import (
	"os"

	"github.com/yacm-app/yacm/internal/applog"
)

// With the NVIDIA driver, WebKitGTK's DMA-BUF renderer often fails and the
// window stays blank or black. YACM then turns that renderer off, unless the
// user set WEBKIT_DISABLE_DMABUF_RENDERER themselves (to 0 to keep it).
// The web process WebKit starts inherits the variable.
const nvidiaDriver = "/proc/driver/nvidia/version"

// startHidden: on Linux the window is shown at once and placed a moment
// later. With StartHidden, Wails (2.17) queues a hide and shows the window
// right away, so it is mapped, withdrawn and mapped again; under mutter on
// X11 that race sometimes leaves it unmapped and iconic (WM_STATE Iconic),
// and later WindowShow calls (the fallback, a second start) do not bring it
// back.
const startHidden = false

func webkitWorkarounds() {
	applog.Infof("desktop session: %s, %s", envOr("XDG_SESSION_TYPE", "unknown"), envOr("XDG_CURRENT_DESKTOP", "unknown"))
	if needDMABUFOff(os.LookupEnv, fileExists) {
		_ = os.Setenv("WEBKIT_DISABLE_DMABUF_RENDERER", "1")
		applog.Infof("NVIDIA driver: WebKit DMA-BUF renderer turned off (WEBKIT_DISABLE_DMABUF_RENDERER=0 keeps it)")
	}
}

func needDMABUFOff(lookup func(string) (string, bool), exists func(string) bool) bool {
	if _, set := lookup("WEBKIT_DISABLE_DMABUF_RENDERER"); set {
		return false
	}
	return exists(nvidiaDriver)
}

func envOr(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

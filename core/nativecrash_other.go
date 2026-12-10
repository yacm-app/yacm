// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

//go:build !windows

package core

// watchNativeCrashes: on Linux and macOS faults outside Go reach Go's
// signal handler, which writes them to crash.log.
func watchNativeCrashes(string) {}

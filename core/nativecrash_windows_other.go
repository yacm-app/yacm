// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

//go:build windows && !amd64

package core

import "unsafe"

// unwindContext: only the faulting address is logged on these systems.
func unwindContext(unsafe.Pointer) []uintptr { return nil }

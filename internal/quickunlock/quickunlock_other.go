// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

//go:build !windows && !darwin

package quickunlock

// New returns the system's key store: none on this system.
func New(dir string) Store { return nil }

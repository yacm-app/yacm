// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package core

import (
	"runtime"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The crash log names the module of an address, and on x64 walks the stack
// from a CONTEXT.
func TestNativeCrashWhere(t *testing.T) {
	pc, _, _, _ := runtime.Caller(0)
	if s := codeAt(pc); !strings.Contains(s, ".exe+0x") {
		t.Errorf("own code: %s", s)
	}
	if s := codeAt(procSetUnhandledExceptionFilter.Addr()); !strings.HasPrefix(strings.ToLower(s), "kernel") {
		t.Errorf("kernel32: %s", s)
	}
	if runtime.GOARCH != "amd64" {
		return
	}
	buf := make([]byte, 1232+16)
	off := (16 - uintptr(unsafe.Pointer(&buf[0]))%16) % 16
	ctx := unsafe.Pointer(&buf[off])
	windows.NewLazySystemDLL("kernel32.dll").NewProc("RtlCaptureContext").Call(uintptr(ctx))
	pcs := unwindContext(ctx)
	if len(pcs) < 3 {
		t.Fatalf("stack %d frames", len(pcs))
	}
	var names []string
	for _, p := range pcs {
		names = append(names, codeAt(p))
	}
	if !strings.Contains(strings.Join(names, " "), ".exe+0x") {
		t.Errorf("stack without this program: %v", names)
	}
}

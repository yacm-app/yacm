// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package core

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	ntdll                      = windows.NewLazySystemDLL("ntdll.dll")
	procRtlLookupFunctionEntry = ntdll.NewProc("RtlLookupFunctionEntry")
	procRtlVirtualUnwind       = ntdll.NewProc("RtlVirtualUnwind")
)

// The x64 CONTEXT: its size and where Rip and Rsp are.
const (
	contextSize = 1232
	contextRsp  = 0x98
	contextRip  = 0xF8
)

// unwindContext walks the stack of a fault from its CONTEXT, with the
// unwind data of each module (Go writes it for its own code too).
func unwindContext(ctx unsafe.Pointer) []uintptr {
	if ctx == nil {
		return nil
	}
	buf := make([]byte, contextSize+16) // CONTEXT is 16-byte aligned
	off := (16 - uintptr(unsafe.Pointer(&buf[0]))%16) % 16
	c := unsafe.Pointer(&buf[off])
	copy(unsafe.Slice((*byte)(c), contextSize), unsafe.Slice((*byte)(ctx), contextSize))
	rip := (*uintptr)(unsafe.Add(c, contextRip))
	rsp := (*uintptr)(unsafe.Add(c, contextRsp))
	var pcs []uintptr
	for i := 0; i < 32 && *rip != 0; i++ {
		pcs = append(pcs, *rip)
		var base uintptr
		fe, _, _ := procRtlLookupFunctionEntry.Call(*rip, uintptr(unsafe.Pointer(&base)), 0)
		if fe == 0 { // a leaf function: the return address is on top of the stack
			var ret uintptr
			if windows.ReadProcessMemory(windows.CurrentProcess(), *rsp, (*byte)(unsafe.Pointer(&ret)), unsafe.Sizeof(ret), nil) != nil {
				break
			}
			*rip = ret
			*rsp += 8
			continue
		}
		var handlerData, frame uintptr
		procRtlVirtualUnwind.Call(0, base, *rip, fe, uintptr(c), uintptr(unsafe.Pointer(&handlerData)), uintptr(unsafe.Pointer(&frame)), 0)
	}
	return pcs
}

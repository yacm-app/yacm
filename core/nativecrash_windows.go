// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package core

// Faults outside Go. A fault on a thread Go did not start (Windows' thread
// pool, a COM or WebView2 thread) never reaches Go's handler, and Go turns
// off Windows Error Reporting, so YACM ended without a word anywhere. The
// unhandled exception filter writes the fault and the stack to crash.log
// first, then lets the process end as before.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	procSetUnhandledExceptionFilter = windows.NewLazySystemDLL("kernel32.dll").NewProc("SetUnhandledExceptionFilter")

	crashMu   sync.Mutex
	crashPath string
	crashCB   uintptr
	crashPrev uintptr // the filter set before ours, called after it
)

type exceptionRecord struct {
	Code    uint32
	Flags   uint32
	Next    uintptr
	Address uintptr
	NParams uint32
	_       uint32
	Params  [15]uintptr
}

type exceptionPointers struct {
	Record  *exceptionRecord
	Context unsafe.Pointer
}

// watchNativeCrashes sets the filter; call it again later in case a library
// set its own in between (that one is then called after ours).
func watchNativeCrashes(dir string) {
	crashMu.Lock()
	defer crashMu.Unlock()
	if dir != "" {
		crashPath = filepath.Join(dir, "crash.log")
	}
	if crashCB == 0 {
		crashCB = windows.NewCallback(nativeCrash)
	}
	prev, _, _ := procSetUnhandledExceptionFilter.Call(crashCB)
	if prev != crashCB {
		crashPrev = prev
	}
}

func nativeCrash(ep *exceptionPointers) uintptr {
	r := ep.Record
	var b strings.Builder
	fmt.Fprintf(&b, "%s fault outside Go: exception 0x%08x at %s, thread %d",
		time.Now().Format("2006-01-02 15:04:05.000"), r.Code, codeAt(r.Address), windows.GetCurrentThreadId())
	if r.Code == 0xC0000005 && r.NParams >= 2 { // access violation: read, write, execute
		op := map[uintptr]string{0: "reading", 1: "writing", 8: "executing"}[r.Params[0]]
		fmt.Fprintf(&b, ", %s 0x%x", op, r.Params[1])
	}
	b.WriteString("\n")
	for _, pc := range unwindContext(ep.Context) {
		fmt.Fprintf(&b, "  %s\n", codeAt(pc))
	}
	crashMu.Lock()
	p, prev := crashPath, crashPrev
	crashMu.Unlock()
	if f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
		_, _ = f.WriteString(b.String())
		f.Close()
	}
	if prev != 0 {
		v, _, _ := syscall.SyscallN(prev, uintptr(unsafe.Pointer(ep)))
		return v
	}
	return 0 // EXCEPTION_CONTINUE_SEARCH
}

// codeAt names the module an address is in: "combase.dll+0x1a2b3".
func codeAt(pc uintptr) string {
	var h windows.Handle
	const fromAddress, unchanged = 0x4, 0x2
	r, _, _ := procGetModuleHandleExW.Call(fromAddress|unchanged, pc, uintptr(unsafe.Pointer(&h)))
	if r == 0 || h == 0 {
		return fmt.Sprintf("0x%x", pc)
	}
	var name [windows.MAX_PATH]uint16
	n, _ := windows.GetModuleFileName(h, &name[0], uint32(len(name)))
	return fmt.Sprintf("%s+0x%x", filepath.Base(windows.UTF16ToString(name[:n])), pc-uintptr(h))
}

var procGetModuleHandleExW = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetModuleHandleExW")

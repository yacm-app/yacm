// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package quickunlock

import (
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The interface ids as the Windows SDK has them: a wrong digit makes
// Windows answer E_NOINTERFACE (0x80004002).
func TestInterfaceIDs(t *testing.T) {
	for _, c := range []struct {
		name string
		got  string
		want string
	}{
		{"IUserConsentVerifierStatics", iidUserConsentVerifierStatics.String(), "AF4F3F91-564C-4DDC-B8B5-973447627C65"},
		{"IUserConsentVerifierInterop", iidUserConsentVerifierInterop.String(), "39E050C3-4E74-441A-8DC0-B81104DF949C"},
		{"IAsyncOperation<UserConsentVerificationResult>", iidAsyncVerification.String(), "FD596FFD-2318-558F-9DBE-D21DF43764A5"},
		{"IAsyncInfo", iidAsyncInfo.String(), "00000036-0000-0000-C000-000000000046"},
	} {
		if strings.Trim(c.got, "{}") != c.want {
			t.Errorf("%s: %s, want %s", c.name, c.got, c.want)
		}
	}
}

// A COM method's out value arrives even when Go moves the goroutine's
// stack between taking its address and the call (it grows here, at a
// different depth each time). It used to land in the old stack, and YACM
// crashed after Windows Hello confirmed the user.
func TestCallOutValue(t *testing.T) {
	var vt [64]uintptr
	vt[3] = windows.NewCallback(func(this uintptr, out *int32) uintptr {
		*out = 42
		return 0
	})
	obj := &iunknown{vtbl: &vt}
	var grow func(n int) int32
	grow = func(n int) int32 {
		if n > 0 {
			var pad [64]byte
			return grow(n-1) + int32(pad[n%64])
		}
		var v int32
		obj.call(3, uintptr(unsafe.Pointer(&v)))
		return v
	}
	for depth := 0; depth < 400; depth++ {
		ch := make(chan int32)
		go func() { ch <- grow(depth) }()
		if v := <-ch; v != 42 {
			t.Fatalf("depth %d: got %d", depth, v)
		}
	}
}

// Asking whether Windows Hello is there goes through WinRT on a thread of
// its own each time; the multithreaded apartment outlives those threads.
func TestAvailableTwice(t *testing.T) {
	h := New(t.TempDir()).(*hello)
	for i := 0; i < 3; i++ {
		ok, why := h.Available()
		t.Logf("available: %v %s", ok, why)
	}
	if !keepMTA() {
		t.Error("CoIncrementMTAUsage failed")
	}
}

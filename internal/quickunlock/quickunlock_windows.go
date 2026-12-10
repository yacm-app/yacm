// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package quickunlock

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// New returns Windows Hello with DPAPI; the keys are files under dir.
func New(dir string) Store { return &hello{dir: filepath.Join(dir, "quick-unlock")} }

type hello struct {
	dir string
	mu  sync.Mutex
}

func (h *hello) Name() string { return "Windows Hello" }

func (h *hello) path(id string) string { return filepath.Join(h.dir, id+".bin") }

func (h *hello) Has(id string) bool {
	_, err := os.Stat(h.path(id))
	return err == nil
}

func (h *hello) Delete(id string) error {
	err := os.Remove(h.path(id))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func entropy(id string) []byte { return []byte("YACM quick unlock " + id) }

func (h *hello) Verify(reason string) error { return h.verify(reason) }

func (h *hello) Save(id string, key []byte) error {
	blob, err := protect(key, entropy(id))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(h.dir, 0o700); err != nil {
		return err
	}
	tmp := h.path(id) + ".tmp"
	if err := os.WriteFile(tmp, blob, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, h.path(id))
}

func (h *hello) Load(id string, reason string) ([]byte, error) {
	blob, err := os.ReadFile(h.path(id))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotSet
	} else if err != nil {
		return nil, err
	}
	if err := h.verify(reason); err != nil {
		return nil, err
	}
	return unprotect(blob, entropy(id))
}

func (h *hello) Available() (bool, string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	v, err := winrt(false, func(statics *iunknown) (int32, error) {
		op, err := statics.callObj(6) // CheckAvailabilityAsync
		if err != nil {
			return 0, err
		}
		defer op.release()
		return wait(op, 10*time.Second, nil, false)
	})
	if err != nil {
		return false, err.Error()
	}
	switch v {
	case 0:
		return true, ""
	case 1:
		return false, "no Windows Hello device (camera, fingerprint reader or PIN) is set up"
	case 2:
		return false, "Windows Hello is not set up for this user (Settings > Accounts > Sign-in options)"
	case 3:
		return false, "Windows Hello is turned off by a policy"
	case 4:
		return false, "the Windows Hello device is busy"
	}
	return false, fmt.Sprintf("Windows Hello is not available (%d)", v)
}

// helloMode says how Windows Hello is asked; YACM_HELLO picks one while
// the crash after the PIN is found:
//   - "" or "window": over YACM's window, from a thread of our own in the
//     multithreaded apartment;
//   - "sta": over YACM's window, from a thread of our own in a
//     single-threaded apartment with a message loop, as on a UI thread;
//   - "plain": without a window (the dialog may open behind YACM).
func helloMode() string {
	switch m := os.Getenv("YACM_HELLO"); m {
	case "sta", "plain":
		return m
	}
	return "window"
}

// verify asks Windows Hello to confirm the user.
func (h *hello) verify(reason string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	mode := helloMode()
	Logf("Windows Hello: asking (%s)", mode)
	v, err := winrt(mode == "sta", func(statics *iunknown) (int32, error) {
		msg, err := hstring(reason)
		if err != nil {
			return 0, err
		}
		defer procWindowsDeleteString.Call(msg)
		var op *iunknown
		// Over the YACM window when there is one, so the dialog is in front.
		if hwnd := mainWindow(); hwnd != 0 && mode != "plain" {
			var interop *iunknown
			if statics.query(&iidUserConsentVerifierInterop, &interop) == nil {
				defer interop.release()
				var p unsafe.Pointer
				hr := interop.call(6, hwnd, msg, uintptr(unsafe.Pointer(&iidAsyncVerification)), uintptr(unsafe.Pointer(&p)))
				Logf("Windows Hello: dialog over window 0x%x: 0x%08x", hwnd, uint32(hr))
				if hr == 0 && p != nil {
					op = (*iunknown)(p)
				}
			}
		}
		var tick func()
		if op == nil {
			// The dialog may take the foreground, and is brought there.
			procAllowSetForegroundWindow.Call(0xFFFFFFFF) // ASFW_ANY
			var p unsafe.Pointer
			if hr := statics.call(7, msg, uintptr(unsafe.Pointer(&p))); hr != 0 { // RequestVerificationAsync
				return 0, fmt.Errorf("Windows Hello: 0x%08x", uint32(hr))
			}
			Logf("Windows Hello: dialog without a window")
			op = (*iunknown)(p)
			tick = frontDialog()
		}
		defer op.release()
		v, err := wait(op, 5*time.Minute, tick, true)
		Logf("Windows Hello: answered %d %v", v, err)
		return v, err
	})
	if err != nil {
		return err
	}
	switch v {
	case 0:
		return nil
	case 6:
		return ErrCanceled
	case 5:
		return errors.New("Windows Hello: too many attempts")
	case 1, 2:
		return errors.New("Windows Hello is not set up on this computer")
	case 3:
		return errors.New("Windows Hello is turned off by a policy")
	case 4:
		return errors.New("the Windows Hello device is busy")
	}
	return fmt.Errorf("Windows Hello did not confirm (%d)", v)
}

// ---- DPAPI ----

func protect(data, ent []byte) ([]byte, error) {
	in := windows.DataBlob{Size: uint32(len(data)), Data: &data[0]}
	e := windows.DataBlob{Size: uint32(len(ent)), Data: &ent[0]}
	var out windows.DataBlob
	if err := windows.CryptProtectData(&in, nil, &e, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return nil, err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	return append([]byte(nil), unsafe.Slice(out.Data, out.Size)...), nil
}

func unprotect(blob, ent []byte) ([]byte, error) {
	if len(blob) == 0 {
		return nil, ErrNotSet
	}
	in := windows.DataBlob{Size: uint32(len(blob)), Data: &blob[0]}
	e := windows.DataBlob{Size: uint32(len(ent)), Data: &ent[0]}
	var out windows.DataBlob
	if err := windows.CryptUnprotectData(&in, nil, &e, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return nil, err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	b := unsafe.Slice(out.Data, out.Size)
	key := append([]byte(nil), b...)
	for i := range b {
		b[i] = 0
	}
	return key, nil
}

// ---- WinRT, called through the COM vtables ----

var (
	combase                    = windows.NewLazySystemDLL("combase.dll")
	procRoInitialize           = combase.NewProc("RoInitialize")
	procRoUninitialize         = combase.NewProc("RoUninitialize")
	procRoGetActivationFactory = combase.NewProc("RoGetActivationFactory")
	procWindowsCreateString    = combase.NewProc("WindowsCreateString")
	procWindowsDeleteString    = combase.NewProc("WindowsDeleteString")

	ole32                   = windows.NewLazySystemDLL("ole32.dll")
	procCoIncrementMTAUsage = ole32.NewProc("CoIncrementMTAUsage")

	user32                        = windows.NewLazySystemDLL("user32.dll")
	procEnumWindows               = user32.NewProc("EnumWindows")
	procIsWindowVisible           = user32.NewProc("IsWindowVisible")
	procGetWindow                 = user32.NewProc("GetWindow")
	procGetWindowThreadProcessId  = user32.NewProc("GetWindowThreadProcessId")
	procPeekMessageW              = user32.NewProc("PeekMessageW")
	procTranslateMessage          = user32.NewProc("TranslateMessage")
	procDispatchMessageW          = user32.NewProc("DispatchMessageW")
	procMsgWaitForMultipleObjects = user32.NewProc("MsgWaitForMultipleObjects")
	procFindWindowW               = user32.NewProc("FindWindowW")
	procSetForegroundWindow       = user32.NewProc("SetForegroundWindow")
	procAllowSetForegroundWindow  = user32.NewProc("AllowSetForegroundWindow")

	// Windows.Security.Credentials.UI.IUserConsentVerifierStatics
	iidUserConsentVerifierStatics = windows.GUID{Data1: 0xAF4F3F91, Data2: 0x564C, Data3: 0x4DDC, Data4: [8]byte{0xB8, 0xB5, 0x97, 0x34, 0x47, 0x62, 0x7C, 0x65}}
	// IUserConsentVerifierInterop (userconsentverifierinterop.h)
	iidUserConsentVerifierInterop = windows.GUID{Data1: 0x39E050C3, Data2: 0x4E74, Data3: 0x441A, Data4: [8]byte{0x8D, 0xC0, 0xB8, 0x11, 0x04, 0xDF, 0x94, 0x9C}}
	// IAsyncOperation<UserConsentVerificationResult>
	iidAsyncVerification = windows.GUID{Data1: 0xFD596FFD, Data2: 0x2318, Data3: 0x558F, Data4: [8]byte{0x9D, 0xBE, 0xD2, 0x1D, 0xF4, 0x37, 0x64, 0xA5}}
	// IAsyncInfo
	iidAsyncInfo = windows.GUID{Data1: 0x00000036, Data2: 0x0000, Data3: 0x0000, Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
)

const classUserConsentVerifier = "Windows.Security.Credentials.UI.UserConsentVerifier"

type iunknown struct{ vtbl *[64]uintptr }

// call calls method i of the vtable. Callers pass the addresses of out
// values as uintptr; uintptrescapes moves those values to the heap and
// keeps them alive. Without it they stayed on the goroutine stack, which
// Go may move (grow or shrink) between the conversion and the call:
// Windows then wrote the result into freed stack memory, and YACM crashed
// after Windows Hello confirmed the user.
//
//go:uintptrescapes
func (u *iunknown) call(i int, args ...uintptr) uintptr {
	r, _, _ := syscall.SyscallN(u.vtbl[i], append([]uintptr{uintptr(unsafe.Pointer(u))}, args...)...)
	return r
}

func (u *iunknown) release() { u.call(2) }

func (u *iunknown) query(iid *windows.GUID, out **iunknown) error {
	var p unsafe.Pointer
	if hr := u.call(0, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&p))); hr != 0 {
		return fmt.Errorf("QueryInterface: 0x%08x", uint32(hr))
	}
	*out = (*iunknown)(p)
	return nil
}

// callObj calls a method whose only argument is the result object.
func (u *iunknown) callObj(i int) (*iunknown, error) {
	var p unsafe.Pointer
	if hr := u.call(i, uintptr(unsafe.Pointer(&p))); hr != 0 || p == nil {
		return nil, fmt.Errorf("Windows Hello: 0x%08x", uint32(hr))
	}
	return (*iunknown)(p), nil
}

func hstring(s string) (uintptr, error) {
	u, err := windows.UTF16FromString(s)
	if err != nil {
		return 0, err
	}
	var h uintptr
	if hr, _, _ := procWindowsCreateString.Call(uintptr(unsafe.Pointer(&u[0])), uintptr(len(u)-1), uintptr(unsafe.Pointer(&h))); hr != 0 {
		return 0, fmt.Errorf("WindowsCreateString: 0x%08x", uint32(hr))
	}
	return h, nil
}

var (
	mtaOnce   sync.Once
	mtaKept   bool
	mtaCookie uintptr
)

// keepMTA keeps the multithreaded apartment for the life of the process.
// Our thread was its only member, so RoUninitialize ended it while Windows
// still released parts of the finished verification on threads of its
// own; they then crashed outside Go, and YACM closed after the PIN without
// a word in the logs.
func keepMTA() bool {
	mtaOnce.Do(func() {
		hr, _, _ := procCoIncrementMTAUsage.Call(uintptr(unsafe.Pointer(&mtaCookie)))
		mtaKept = hr == 0
	})
	return mtaKept
}

// winrt runs f with the UserConsentVerifier statics on a thread of its own
// in the multithreaded apartment, or with sta in a single-threaded one
// whose messages wait (see pump) dispatches.
func winrt(sta bool, f func(statics *iunknown) (int32, error)) (int32, error) {
	type res struct {
		v   int32
		err error
	}
	ch := make(chan res, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		kept := keepMTA()
		apartment := uintptr(1) // RO_INIT_MULTITHREADED
		if sta {
			apartment = 0
			pumping = true
			defer func() { pumping = false }()
		}
		// S_FALSE: already so; RPC_E_CHANGED_MODE: the thread is in another
		// apartment, which serves as well.
		switch hr, _, _ := procRoInitialize.Call(apartment); uint32(hr) {
		case 0, 1:
			if kept || sta { // otherwise the thread stays in the MTA to keep it
				defer procRoUninitialize.Call()
			}
		case 0x80010106:
		default:
			ch <- res{err: fmt.Errorf("Windows Hello is not available (RoInitialize 0x%08x)", uint32(hr))}
			return
		}
		cls, err := hstring(classUserConsentVerifier)
		if err != nil {
			ch <- res{err: err}
			return
		}
		defer procWindowsDeleteString.Call(cls)
		var p unsafe.Pointer
		if hr, _, _ := procRoGetActivationFactory.Call(cls, uintptr(unsafe.Pointer(&iidUserConsentVerifierStatics)), uintptr(unsafe.Pointer(&p))); hr != 0 || p == nil {
			ch <- res{err: fmt.Errorf("Windows Hello is not available on this Windows (0x%08x)", uint32(hr))}
			return
		}
		statics := (*iunknown)(p)
		defer statics.release()
		v, err := f(statics)
		ch <- res{v, err}
	}()
	r := <-ch
	return r.v, r.err
}

// pumping: the thread of the request is a single-threaded apartment, whose
// messages wait dispatches. Only one request runs at a time (hello.mu).
var pumping bool

// pause waits d, dispatching the thread's messages when it has a loop.
func pause(d time.Duration) {
	if !pumping {
		time.Sleep(d)
		return
	}
	end := time.Now().Add(d)
	var m winMsg
	for {
		for {
			if r, _, _ := procPeekMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0, 1); r == 0 { // PM_REMOVE
				break
			}
			procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
			procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
		}
		left := time.Until(end)
		if left <= 0 {
			return
		}
		procMsgWaitForMultipleObjects.Call(0, 0, 0, uintptr(left/time.Millisecond)+1, 0x04FF) // QS_ALLINPUT
	}
}

type winMsg struct {
	hwnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	x, y    int32
	private uint32
}

// frontDialog returns a step that brings the Windows Hello dialog, opened
// without a window, to the front once it is there.
func frontDialog() func() {
	done := false
	cls, _ := windows.UTF16PtrFromString("Credential Dialog Xaml Host")
	return func() {
		if done {
			return
		}
		if w, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(cls)), 0); w != 0 {
			procSetForegroundWindow.Call(w)
			done = true
			Logf("Windows Hello: dialog brought to the front")
		}
	}
}

// wait polls an IAsyncOperation of an enum until it is done and returns
// the result; tick, if any, runs at each poll, and logged logs the end.
func wait(op *iunknown, most time.Duration, tick func(), logged bool) (int32, error) {
	var info *iunknown
	if err := op.query(&iidAsyncInfo, &info); err != nil {
		return 0, err
	}
	defer info.release()
	end := time.Now().Add(most)
	for {
		var status int32
		info.call(7, uintptr(unsafe.Pointer(&status))) // get_Status
		if tick != nil {
			tick()
		}
		if logged && status != 0 {
			Logf("Windows Hello: done (status %d)", status)
		}
		switch status {
		case 1: // Completed
			var v int32
			if hr := op.call(8, uintptr(unsafe.Pointer(&v))); hr != 0 { // GetResults
				return 0, fmt.Errorf("Windows Hello: 0x%08x", uint32(hr))
			}
			return v, nil
		case 2:
			return 0, ErrCanceled
		case 3:
			var code int32
			info.call(8, uintptr(unsafe.Pointer(&code))) // get_ErrorCode
			return 0, fmt.Errorf("Windows Hello: 0x%08x", uint32(code))
		}
		if time.Now().After(end) {
			info.call(9) // Cancel
			return 0, errors.New("Windows Hello did not answer")
		}
		pause(50 * time.Millisecond)
	}
}

var (
	enumOnce sync.Once
	enumCB   uintptr
	enumMu   sync.Mutex
	enumHit  uintptr
)

// mainWindow finds YACM's visible top-level window.
func mainWindow() uintptr {
	enumOnce.Do(func() {
		enumCB = windows.NewCallback(func(hwnd, _ uintptr) uintptr {
			var pid uint32
			procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
			if pid != uint32(os.Getpid()) {
				return 1
			}
			if v, _, _ := procIsWindowVisible.Call(hwnd); v == 0 {
				return 1
			}
			if owner, _, _ := procGetWindow.Call(hwnd, 4); owner != 0 { // GW_OWNER
				return 1
			}
			enumHit = hwnd
			return 0
		})
	})
	enumMu.Lock()
	defer enumMu.Unlock()
	enumHit = 0
	procEnumWindows.Call(enumCB, 0)
	return enumHit
}

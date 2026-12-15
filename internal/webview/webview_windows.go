// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

//go:build windows && desktop

package webview

// Browser views over YACM's window with WebView2, the engine Wails uses for
// YACM's own window. Each view is a WebView2 controller in a child window of
// its own, kept above Wails' view (a new child window would go below it),
// with its own environment: its user data folder (one per session: cookies,
// storage, cache) and, for jump hosts, a proxy. What WebView2 reports goes
// into yacm.log.
//
// WebView2 must be used from the thread that runs the window. Every call
// from Go is queued for it: YACM's window procedure is subclassed and runs
// the queue on a registered message. Events come back on that thread.

import (
	"bytes"
	"encoding/pem"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"

	"github.com/wailsapp/go-webview2/pkg/combridge"
	"github.com/wailsapp/go-webview2/webviewloader"
	"github.com/yacm-app/yacm/internal/applog"
	"golang.org/x/sys/windows"
)

// Available says whether web pages open in YACM's window here.
const Available = true

// windowClass is the class of YACM's window (core/window.go).
const windowClass = "YACMWindow"

var (
	user32                       = windows.NewLazySystemDLL("user32.dll")
	procEnumWindows              = user32.NewProc("EnumWindows")
	procGetWindowThreadProcessId = user32.NewProc("GetWindowThreadProcessId")
	procGetClassNameW            = user32.NewProc("GetClassNameW")
	procGetWindowLongPtrW        = user32.NewProc("GetWindowLongPtrW")
	procSetWindowLongPtrW        = user32.NewProc("SetWindowLongPtrW")
	procCallWindowProcW          = user32.NewProc("CallWindowProcW")
	procPostMessageW             = user32.NewProc("PostMessageW")
	procRegisterWindowMessageW   = user32.NewProc("RegisterWindowMessageW")
	procGetDpiForWindow          = user32.NewProc("GetDpiForWindow")
	procRegisterClassExW         = user32.NewProc("RegisterClassExW")
	procCreateWindowExW          = user32.NewProc("CreateWindowExW")
	procDestroyWindow            = user32.NewProc("DestroyWindow")
	procSetWindowPos             = user32.NewProc("SetWindowPos")
	procShowWindow               = user32.NewProc("ShowWindow")
	procDefWindowProcW           = user32.NewProc("DefWindowProcW")
	procGetModuleHandleW         = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetModuleHandleW")
)

const (
	gwlpWndProc  = ^uintptr(3) // GWLP_WNDPROC, -4
	wmMove       = 0x0003
	wmDpiChanged = 0x02E0

	wsChild        = 0x40000000
	wsClipChildren = 0x02000000
	wsClipSiblings = 0x04000000
	swpNoActivate  = 0x0010
	swpShowWindow  = 0x0040
	swHide         = 0
)

const hostClass = "YACMWebHost"

// wndClassEx is WNDCLASSEXW.
type wndClassEx struct {
	size                uint32
	style               uint32
	wndProc             uintptr
	clsExtra, wndExtra  int32
	instance, icon      uintptr
	cursor, background  uintptr
	menuName, className *uint16
	iconSm              uintptr
}

var hostClassOnce = sync.OnceValue(func() error {
	name, _ := windows.UTF16PtrFromString(hostClass)
	inst, _, _ := procGetModuleHandleW.Call(0)
	wc := wndClassEx{wndProc: procDefWindowProcW.Addr(), instance: inst, className: name}
	wc.size = uint32(unsafe.Sizeof(wc))
	if r, _, err := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
		return fmt.Errorf("RegisterClassEx: %v", err)
	}
	return nil
})

// newHost makes the hidden child window a view lives in.
func newHost() (uintptr, error) {
	if err := hostClassOnce(); err != nil {
		return 0, err
	}
	name, _ := windows.UTF16PtrFromString(hostClass)
	inst, _, _ := procGetModuleHandleW.Call(0)
	h, _, err := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(name)), 0, wsChild|wsClipChildren|wsClipSiblings,
		0, 0, 1, 1, ui.hwnd, 0, inst, 0)
	if h == 0 {
		return 0, fmt.Errorf("CreateWindowEx: %v", err)
	}
	return h, nil
}

// ---- the window's thread ----

var ui struct {
	sync.Mutex
	hwnd  uintptr
	old   uintptr // Wails' window procedure
	msg   atomic.Uint32
	queue []func()
	views map[string]*view
}

// attach finds YACM's window and subclasses it, once.
func attach() error {
	ui.Lock()
	defer ui.Unlock()
	if ui.hwnd != 0 {
		return nil
	}
	h := findWindow()
	if h == 0 {
		return errors.New("YACM's window was not found")
	}
	name, _ := windows.UTF16PtrFromString("YACMWebView")
	m, _, _ := procRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(name)))
	if m == 0 {
		return errors.New("RegisterWindowMessage failed")
	}
	ui.msg.Store(uint32(m))
	old, _, _ := procGetWindowLongPtrW.Call(h, gwlpWndProc)
	if old == 0 {
		return errors.New("YACM's window has no window procedure")
	}
	ui.old = old
	ui.views = map[string]*view{}
	if prev, _, err := procSetWindowLongPtrW.Call(h, gwlpWndProc, windows.NewCallback(wndProc)); prev == 0 {
		return fmt.Errorf("SetWindowLongPtr: %v", err)
	}
	ui.hwnd = h
	return nil
}

func findWindow() uintptr {
	var found uintptr
	pid := uint32(os.Getpid())
	cb := syscall.NewCallback(func(hwnd, _ uintptr) uintptr {
		var wpid uint32
		procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&wpid)))
		if wpid != pid {
			return 1
		}
		buf := make([]uint16, 64)
		n, _, _ := procGetClassNameW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
		if n > 0 && windows.UTF16ToString(buf[:n]) == windowClass {
			found = hwnd
			return 0
		}
		return 1
	})
	procEnumWindows.Call(cb, 0)
	return found
}

func wndProc(hwnd, msg, wp, lp uintptr) uintptr {
	if m := ui.msg.Load(); m != 0 && uint32(msg) == m {
		runQueue()
		return 0
	}
	r, _, _ := procCallWindowProcW.Call(ui.old, hwnd, msg, wp, lp)
	switch msg {
	case wmMove:
		for _, v := range allViews() {
			if v.ctrl != nil {
				v.ctrl.call(23) // NotifyParentWindowPositionChanged: popups and IME
			}
		}
	case wmDpiChanged:
		for _, v := range allViews() {
			v.applyPlace()
		}
	}
	return r
}

// onUI queues f for the window's thread.
func onUI(f func()) {
	ui.Lock()
	ui.queue = append(ui.queue, f)
	h, m := ui.hwnd, ui.msg.Load()
	ui.Unlock()
	if h != 0 {
		procPostMessageW.Call(h, uintptr(m), 0, 0)
	}
}

func runQueue() {
	ui.Lock()
	q := ui.queue
	ui.queue = nil
	ui.Unlock()
	for _, f := range q {
		func() {
			// A panic here would end YACM: it runs inside the window
			// procedure, called from Windows.
			defer func() {
				if p := recover(); p != nil {
					fmt.Fprintln(os.Stderr, "webview:", p)
				}
			}()
			f()
		}()
	}
}

func viewOf(id string) *view {
	ui.Lock()
	defer ui.Unlock()
	return ui.views[id]
}

func allViews() []*view {
	ui.Lock()
	defer ui.Unlock()
	vs := make([]*view, 0, len(ui.views))
	for _, v := range ui.views {
		vs = append(vs, v)
	}
	return vs
}

// ---- COM ----

type iunknown struct{ vtbl *[128]uintptr }

// call calls method i of the vtable. uintptrescapes keeps the values whose
// addresses callers pass alive and in place (see internal/quickunlock).
//
//go:uintptrescapes
func (u *iunknown) call(i int, args ...uintptr) uintptr {
	r, _, _ := syscall.SyscallN(u.vtbl[i], append([]uintptr{uintptr(unsafe.Pointer(u))}, args...)...)
	return r
}

func (u *iunknown) addRef()  { u.call(1) }
func (u *iunknown) release() { u.call(2) }

func (u *iunknown) query(iid *windows.GUID) *iunknown {
	var p *iunknown
	if hr := u.call(0, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&p))); hr != 0 {
		return nil
	}
	return p
}

// obj calls a getter of an interface.
func (u *iunknown) obj(i int) *iunknown {
	var p *iunknown
	if hr := u.call(i, uintptr(unsafe.Pointer(&p))); hr != 0 {
		return nil
	}
	return p
}

// str calls a getter of a string, which the caller frees.
func (u *iunknown) str(i int) string {
	var p *uint16
	if hr := u.call(i, uintptr(unsafe.Pointer(&p))); hr != 0 || p == nil {
		return ""
	}
	defer windows.CoTaskMemFree(unsafe.Pointer(p))
	return windows.UTF16PtrToString(p)
}

func (u *iunknown) flag(i int) bool {
	var b int32
	u.call(i, uintptr(unsafe.Pointer(&b)))
	return b != 0
}

func (u *iunknown) setStr(i int, s string) uintptr {
	p, err := windows.UTF16PtrFromString(s)
	if err != nil {
		return uintptr(windows.E_INVALIDARG)
	}
	return u.call(i, uintptr(unsafe.Pointer(p)))
}

// ptr is an interface pointer WebView2 passed to a handler (as a word).
func ptr(p uintptr) *iunknown { return *(**iunknown)(unsafe.Pointer(&p)) }

// The handlers WebView2 calls back. Each is its own interface type, so
// that combridge gives it its own vtable with the interface's IID; all of
// them have one method with two arguments.
type invoker interface {
	combridge.IUnknown
	Invoke(a, b uintptr) uintptr
}

type (
	hController     interface{ invoker }
	hNavStarting    interface{ invoker }
	hNavCompleted   interface{ invoker }
	hSourceChanged  interface{ invoker }
	hHistoryChanged interface{ invoker }
	hTitleChanged   interface{ invoker }
	hNewWindow      interface{ invoker }
	hProcessFailed  interface{ invoker }
	hCertError      interface{ invoker }
	hBasicAuth      interface{ invoker }
	hScript         interface{ invoker }
)

type fn func(a, b uintptr) uintptr

func (f fn) Invoke(a, b uintptr) uintptr { return f(a, b) }

func register[T invoker](iid string) {
	combridge.RegisterVTable[combridge.IUnknown, T](iid, func(this, a, b uintptr) uintptr {
		return combridge.Resolve[T](this).Invoke(a, b)
	})
}

func init() {
	register[hController]("{6c4819f3-c9b7-4260-8127-c9f5bde7f68c}")
	register[hNavStarting]("{9adbe429-f36d-432b-9ddc-f8881fbd76e3}")
	register[hNavCompleted]("{d33a35bf-1c49-4f98-93ab-006e0533fe1c}")
	register[hSourceChanged]("{3c067f9f-5388-4772-8b48-79f7ef1ab37c}")
	register[hHistoryChanged]("{c79a420c-efd9-4058-9295-3e8b4bcab645}")
	register[hTitleChanged]("{f5f2b923-953e-4042-9f95-f3a118e1afd4}")
	register[hNewWindow]("{d4c185fe-c81c-4989-97af-2d3fa7ab5651}")
	register[hProcessFailed]("{79e0aea4-990b-42d9-aa1d-0fcc2e5bc7f1}")
	register[hCertError]("{969b3a26-d85e-4795-8199-fef57344da22}")
	register[hBasicAuth]("{58b4d6c2-18d4-497e-b39b-9a96533fa278}")
	register[hScript]("{49511172-cc67-4bca-9923-137112f4c4cc}")
}

var (
	iidWebView2_10 = mustGUID("{b1690564-6f5a-4983-8e48-31d1143fecdb}")
	iidWebView2_14 = mustGUID("{6daa4f10-4a90-4753-8898-77c5df534165}")
	iidSettings4   = mustGUID("{cb56846c-4168-4d53-b04f-03b6d6796ff2}")
)

func mustGUID(s string) windows.GUID {
	g, err := windows.GUIDFromString(s)
	if err != nil {
		panic(err)
	}
	return g
}

// A closer is a handler object this side keeps alive.
type closer interface{ Close() error }

// ---- the views ----

type view struct {
	id  string
	cfg Config

	// On the window's thread only:
	host          uintptr // the child window of YACM's window the view is in
	placed        bool
	env, ctrl, wv *iunknown
	handlers      []closer
	closed        bool
	loading       bool
	x, y, w, h    int
	visible       bool
	allowed       map[string][]byte // host: the certificate (DER) the user accepted
	tlsAsked      bool
	authTried     map[string]bool
}

func (v *view) send(e Event) {
	if v.cfg.Events != nil {
		v.cfg.Events(e)
	}
}

// fail reports that the view could not be made, which closes the tab.
func (v *view) fail(what string, hr uintptr) {
	msg := what
	if hr != 0 {
		msg = fmt.Sprintf("%s (0x%08x)", what, uint32(hr))
	}
	applog.Warnf("web %s: %s", v.id, msg)
	v.send(Event{Kind: EventError, URI: v.cfg.URL, Error: msg})
	v.send(Event{Kind: EventGone})
}

// Open creates a hidden view and starts loading c.URL.
func Open(id string, c Config) error {
	if err := attach(); err != nil {
		return err
	}
	if err := os.MkdirAll(c.DataDir, 0o700); err != nil {
		return err
	}
	ui.Lock()
	for _, o := range ui.views {
		// One folder, one browser: a second one with other options (another
		// tunnel) cannot start.
		if o.cfg.DataDir == c.DataDir && o.cfg.Proxy != c.Proxy {
			ui.Unlock()
			return errors.New("this session's page is already open in another tab")
		}
	}
	v := &view{id: id, cfg: c, allowed: map[string][]byte{}, authTried: map[string]bool{}}
	ui.views[id] = v
	ui.Unlock()
	onUI(v.create)
	return nil
}

// envDone receives the environment.
type envDone struct{ v *view }

func (d envDone) EnvironmentCompleted(code webviewloader.HRESULT, env *webviewloader.ICoreWebView2Environment) webviewloader.HRESULT {
	v := d.v
	if v.closed {
		return 0
	}
	if code != 0 || env == nil {
		v.fail("the web engine (WebView2) did not start", uintptr(uint32(code)))
		return 0
	}
	env.AddRef()
	v.env = (*iunknown)(unsafe.Pointer(env))
	h := combridge.New[hController](fn(v.controllerDone))
	v.handlers = append(v.handlers, h)
	host, err := newHost()
	if err != nil {
		v.fail("the page's view could not be made: "+err.Error(), 0)
		return 0
	}
	v.host = host
	if hr := v.env.call(3, host, h.Ref()); hr != 0 { // CreateCoreWebView2Controller
		v.fail("the page's view could not be made", hr)
	}
	return 0
}

func (v *view) create() {
	if v.closed {
		return
	}
	args := ""
	if v.cfg.Proxy != "" {
		args = "--proxy-server=" + v.cfg.Proxy
	}
	applog.Infof("web %s: WebView2 for %s (data %s, proxy %q)", v.id, v.cfg.URL, v.cfg.DataDir, v.cfg.Proxy)
	err := webviewloader.CreateCoreWebView2EnvironmentWithOptions(envDone{v},
		webviewloader.WithUserDataFolder(v.cfg.DataDir),
		webviewloader.WithAdditionalBrowserArguments(args))
	if err != nil {
		v.fail("the web engine (WebView2) did not start: "+err.Error(), 0)
	}
}

func (v *view) controllerDone(code, ctrl uintptr) uintptr {
	if uint32(code) != 0 || ctrl == 0 { // an HRESULT: only the low 32 bits count
		v.fail("the page's view could not be made", code)
		return 0
	}
	c := ptr(ctrl)
	c.addRef()
	if v.closed {
		c.call(24) // Close
		c.release()
		return 0
	}
	v.ctrl = c
	v.wv = c.obj(25) // CoreWebView2
	if v.wv == nil {
		v.fail("the page's view could not be made", 0)
		return 0
	}
	applog.Infof("web %s: view ready", v.id)
	c.call(4, 0) // IsVisible = false until placed
	v.settings()
	v.listen()
	v.applyPlace()
	v.wv.setStr(5, v.cfg.URL) // Navigate
	return 0
}

func (v *view) settings() {
	s := v.wv.obj(3)
	if s == nil {
		return
	}
	defer s.release()
	s.call(6, 0)  // IsWebMessageEnabled
	s.call(12, 0) // AreDevToolsEnabled
	s.call(16, 0) // AreHostObjectsAllowed
	if s4 := s.query(&iidSettings4); s4 != nil {
		s4.call(26, 0) // IsPasswordAutosaveEnabled: logins come from YACM's vault
		s4.call(28, 0) // IsGeneralAutofillEnabled
		s4.release()
	}
}

// listen adds the event handlers.
func (v *view) listen() {
	add := func(on *iunknown, i int, h closer, ref uintptr) {
		var token int64
		on.call(i, ref, uintptr(unsafe.Pointer(&token)))
		v.handlers = append(v.handlers, h)
	}
	state := fn(func(_, _ uintptr) uintptr { v.sendState(); return 0 })
	starting := combridge.New[hNavStarting](fn(func(_, _ uintptr) uintptr { v.loading = true; v.sendState(); return 0 }))
	add(v.wv, 7, starting, starting.Ref())
	source := combridge.New[hSourceChanged](state)
	add(v.wv, 11, source, source.Ref())
	history := combridge.New[hHistoryChanged](state)
	add(v.wv, 13, history, history.Ref())
	title := combridge.New[hTitleChanged](state)
	add(v.wv, 46, title, title.Ref())
	done := combridge.New[hNavCompleted](fn(v.navCompleted))
	add(v.wv, 15, done, done.Ref())
	failed := combridge.New[hProcessFailed](fn(v.processFailed))
	add(v.wv, 25, failed, failed.Ref())
	newWin := combridge.New[hNewWindow](fn(v.newWindow))
	add(v.wv, 44, newWin, newWin.Ref())
	if w := v.wv.query(&iidWebView2_10); w != nil {
		auth := combridge.New[hBasicAuth](fn(v.basicAuth))
		add(w, 97, auth, auth.Ref()) // add_BasicAuthenticationRequested
		w.release()
	}
	if w := v.wv.query(&iidWebView2_14); w != nil {
		cert := combridge.New[hCertError](fn(v.certError))
		add(w, 106, cert, cert.Ref()) // add_ServerCertificateErrorDetected
		w.release()
	}
}

func (v *view) sendState() {
	if v.wv == nil || v.closed {
		return
	}
	v.send(Event{Kind: EventState, URI: v.wv.str(4), Title: v.wv.str(48), Loading: v.loading, Back: v.wv.flag(38), Forward: v.wv.flag(39)})
}

var webErrors = map[int32]string{
	6: "the server cannot be reached", 7: "the connection timed out", 8: "the server's response is not valid",
	9: "the connection was aborted", 10: "the connection was reset", 11: "the connection was lost",
	12: "cannot connect", 13: "the host name could not be resolved", 15: "a redirect failed",
	17: "a login is needed", 18: "the proxy needs a login",
	1: "the certificate's name does not match", 2: "the certificate has expired", 3: "the client certificate has errors",
	4: "the certificate was revoked", 5: "the certificate is not valid",
}

var iidNavCompletedArgs2 = mustGUID("{fdf8b738-ee1e-4db2-a329-8d7d7b74d792}")

func (v *view) navCompleted(_, args uintptr) uintptr {
	v.loading = false
	a := ptr(args)
	ok := a.flag(3) // IsSuccess
	var status, httpStatus int32
	a.call(4, uintptr(unsafe.Pointer(&status))) // WebErrorStatus
	if a2 := a.query(&iidNavCompletedArgs2); a2 != nil {
		a2.call(6, uintptr(unsafe.Pointer(&httpStatus))) // HttpStatusCode
		a2.release()
	}
	applog.Infof("web %s: %s loaded: success %v, error status %d, HTTP %d", v.id, v.wv.str(4), ok, status, httpStatus)
	if ok {
		clear(v.authTried)
	} else {
		cert := status >= 1 && status <= 5
		// Cancelled, a certificate YACM asks about itself (WebView2 reports
		// the navigation before it asks), or the request YACM stopped for it.
		if status != 14 && !cert && !(status == 9 && v.tlsAsked) {
			msg := webErrors[status]
			if msg == "" {
				msg = fmt.Sprintf("the page did not load (error %d)", status)
			}
			v.send(Event{Kind: EventError, URI: v.wv.str(4), Error: msg})
		}
	}
	v.sendState()
	return 0
}

func (v *view) processFailed(_, args uintptr) uintptr {
	var kind int32
	ptr(args).call(3, uintptr(unsafe.Pointer(&kind))) // ProcessFailedKind
	applog.Warnf("web %s: a WebView2 process ended (kind %d)", v.id, kind)
	// The browser or the page's process ended.
	if kind == 0 || kind == 1 {
		v.send(Event{Kind: EventGone})
	}
	return 0
}

// newWindow opens a link meant for a new window in the same view.
func (v *view) newWindow(_, args uintptr) uintptr {
	a := ptr(args)
	uri := a.str(3)
	a.call(6, 1) // Handled
	if uri != "" {
		v.wv.setStr(5, uri)
	}
	return 0
}

func (v *view) basicAuth(_, args uintptr) uintptr {
	if v.cfg.Auth == nil {
		return 0
	}
	a := ptr(args)
	host := hostOf(a.str(3))
	user, pass, ok := v.cfg.Auth(host, false, v.authTried[host])
	if !ok {
		return 0 // WebView2 asks itself
	}
	v.authTried[host] = true
	r := a.obj(5) // Response
	if r == nil {
		return 0
	}
	defer r.release()
	r.setStr(4, user)
	p, _ := windows.UTF16FromString(pass)
	r.call(6, uintptr(unsafe.Pointer(&p[0])))
	clear(p)
	return 0
}

// certError lets a certificate the user accepted through, and asks
// (through YACM) about any other.
func (v *view) certError(_, args uintptr) uintptr {
	a := ptr(args)
	uri := a.str(4)
	host := hostOf(uri)
	var pemText string
	if c := a.obj(5); c != nil { // ServerCertificate
		pemText = c.str(9) // ToPemEncoding
		c.release()
	}
	der := derOf(pemText)
	var status int32
	a.call(3, uintptr(unsafe.Pointer(&status))) // ErrorStatus
	if ok := v.allowed[host]; ok != nil && der != nil && bytes.Equal(ok, der) {
		applog.Infof("web %s: certificate of %s (error %d) accepted before", v.id, host, status)
		a.call(7, 0) // Action = ALWAYS_ALLOW
		return 0
	}
	applog.Infof("web %s: certificate of %s not trusted (error %d, %d bytes): asking", v.id, uri, status, len(der))
	a.call(7, 1) // Action = CANCEL
	v.tlsAsked = true
	v.send(Event{Kind: EventTLS, URI: uri, Host: host, CertPEM: pemText})
	return 0
}

func hostOf(uri string) string {
	u, err := url.Parse(uri)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

func derOf(text string) []byte {
	b, _ := pem.Decode([]byte(text))
	if b == nil {
		return nil
	}
	return b.Bytes
}

// applyPlace puts the view where the tab's body is: CSS pixels of YACM's
// page, which fills the window's client area, to the window's pixels. The
// host window goes to the top each time, above Wails' view.
func (v *view) applyPlace() {
	if v.ctrl == nil || v.closed {
		return
	}
	if !v.visible || v.w < 1 || v.h < 1 {
		v.ctrl.call(4, 0) // IsVisible
		procShowWindow.Call(v.host, swHide)
		return
	}
	scale := 1.0
	if procGetDpiForWindow.Find() == nil { // Windows 10 1607 and newer
		if dpi, _, _ := procGetDpiForWindow.Call(ui.hwnd); dpi != 0 {
			scale = float64(dpi) / 96
		}
	}
	px := func(n int) int32 { return int32(math.Round(float64(n) * scale)) }
	x, y, w, h := px(v.x), px(v.y), px(v.x+v.w)-px(v.x), px(v.y+v.h)-px(v.y)
	procSetWindowPos.Call(v.host, 0, uintptr(x), uintptr(y), uintptr(w), uintptr(h), swpNoActivate|swpShowWindow) // HWND_TOP
	putBounds(v.ctrl, rect{0, 0, w, h})
	v.ctrl.call(4, 1) // IsVisible
	if !v.placed {
		v.placed = true
		applog.Infof("web %s: shown at %d,%d %dx%d (scale %.2f)", v.id, x, y, w, h, scale)
	}
}

type rect struct{ left, top, right, bottom int32 }

// Place moves a view to x, y with the size w×h (in the window's points)
// and shows or hides it.
func Place(id string, x, y, w, h int, visible bool) {
	v := viewOf(id)
	if v == nil {
		return
	}
	onUI(func() {
		v.x, v.y, v.w, v.h, v.visible = x, y, w, h, visible
		v.applyPlace()
	})
}

// Navigate acts on a view: "back", "forward", "reload", "stop", "focus",
// or "load" with uri.
func Navigate(id, action, uri string) {
	v := viewOf(id)
	if v == nil {
		return
	}
	onUI(func() {
		if v.wv == nil || v.closed {
			return
		}
		switch action {
		case "back":
			v.wv.call(40)
		case "forward":
			v.wv.call(41)
		case "reload":
			v.wv.call(31)
		case "stop":
			v.wv.call(43)
		case "load":
			v.wv.setStr(5, uri)
		case "focus":
			v.ctrl.call(12, 0) // MoveFocus(PROGRAMMATIC)
		}
	})
}

// noScript is the completion handler of scripts whose result nobody needs.
var noScript = sync.OnceValue(func() *combridge.ComObject[hScript] {
	return combridge.New[hScript](fn(func(_, _ uintptr) uintptr { return 0 }))
})

// Eval runs JavaScript in the page.
func Eval(id, script string) {
	v := viewOf(id)
	if v == nil {
		return
	}
	onUI(func() {
		if v.wv == nil || v.closed {
			return
		}
		p, err := windows.UTF16PtrFromString(script)
		if err != nil {
			return
		}
		v.wv.call(29, uintptr(unsafe.Pointer(p)), noScript().Ref()) // ExecuteScript
	})
}

// AllowCertificate trusts a certificate (PEM) for host in the view and
// loads uri again.
func AllowCertificate(id, host, pemText, uri string) {
	v := viewOf(id)
	if v == nil {
		return
	}
	der := derOf(pemText)
	onUI(func() {
		if der != nil {
			v.allowed[host] = der
		}
		v.tlsAsked = false
		if v.wv != nil && !v.closed {
			v.wv.setStr(5, uri)
		}
	})
}

// Close destroys a view.
func Close(id string) {
	ui.Lock()
	v := ui.views[id]
	delete(ui.views, id)
	ui.Unlock()
	if v == nil {
		return
	}
	onUI(func() {
		v.closed = true
		if v.ctrl != nil {
			v.ctrl.call(24) // Close
		}
		for _, u := range []*iunknown{v.wv, v.ctrl, v.env} {
			if u != nil {
				u.release()
			}
		}
		v.wv, v.ctrl, v.env = nil, nil, nil
		if v.host != 0 {
			procDestroyWindow.Call(v.host)
			v.host = 0
		}
		for _, h := range v.handlers {
			h.Close()
		}
		v.handlers = nil
	})
}

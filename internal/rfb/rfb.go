// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

// Package rfb is a VNC client (the Remote Framebuffer protocol, RFC 6143):
// versions 3.3, 3.7 and 3.8; no security, VNC password and Apple Remote
// Desktop logins, and VeNCrypt with X.509 TLS (none, VNC password or user
// and password inside it); Raw, CopyRect, Hextile and ZRLE pictures. It keeps the
// screen in memory (RGBA) and says which parts changed; the caller shows
// them and sends the pointer and the keys.
package rfb

import (
	"bufio"
	"context"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Security types.
const (
	secInvalid = 0
	secNone    = 1
	secVNC     = 2
	secARD     = 30 // Apple Remote Desktop (macOS Screen Sharing)
	secTight   = 16 // TightVNC: a choice of logins inside
	secVeN     = 19 // VeNCrypt (TLS)
)

// VeNCrypt subtypes. The TLS* ones use anonymous Diffie-Hellman, which
// Go's TLS does not have; the X509* ones use the server's certificate.
const (
	venPlain     = 256
	venTLSNone   = 257
	venTLSVnc    = 258
	venTLSPlain  = 259
	venX509None  = 260
	venX509Vnc   = 261
	venX509Plain = 262
)

// ErrAnonTLS: the server offers VeNCrypt only with anonymous TLS. The
// caller may connect again with NoVeNCrypt and another login.
var ErrAnonTLS = errors.New("the VNC server offers TLS only without a certificate (anonymous), which YACM does not do")

// Encodings.
const (
	encRaw         = 0
	encCopyRect    = 1
	encHextile     = 5
	encZRLE        = 16
	encDesktopSize = -223
	encLastRect    = -224
)

// Credentials asks for what the server wants: a password, and for Apple
// Remote Desktop also a user name.
type Credentials func(ctx context.Context, needUser bool) (user, password string, err error)

// Config is how to log in.
type Config struct {
	Credentials Credentials
	// Exclusive asks the server to disconnect other viewers (shared is the
	// default, as in most viewers).
	Exclusive bool
	// Certificate checks the server's TLS certificate (VeNCrypt X.509);
	// nil refuses VeNCrypt.
	Certificate func(*x509.Certificate) error
	// NoVeNCrypt leaves VeNCrypt out of the choice.
	NoVeNCrypt bool
}

// Client is one VNC connection.
type Client struct {
	nc  net.Conn
	r   *bufio.Reader
	wmu sync.Mutex

	Name    string
	Version string // "3.8"
	Auth    string // what was used to log in

	tight bool // logged in with the Tight security type: ServerInit has more
	TLS   bool // the connection is encrypted (VeNCrypt X.509)

	mu     sync.Mutex
	width  int
	height int
	fb     []byte // RGBA, width*height*4

	zr *zrleReader // ZRLE keeps one zlib stream for the whole connection

	// OnUpdate is told which parts changed (after a whole update).
	OnUpdate func(rects []image.Rectangle)
	// OnResize is told the new size of the screen.
	OnResize func(w, h int)
	// OnCutText gets text the server put on its clipboard.
	OnCutText func(text string)
	// OnBell rings.
	OnBell func()
}

// ErrAuth is a refused login.
var ErrAuth = errors.New("the VNC server refused the login")

// Connect logs in on nc and asks for the whole screen.
func Connect(ctx context.Context, nc net.Conn, cfg Config) (*Client, error) {
	c := &Client{nc: nc, r: bufio.NewReaderSize(nc, 64<<10)}
	// Closing is the way to stop a read that works on every connection
	// (SSH channels have no deadlines).
	stop := context.AfterFunc(ctx, func() { nc.Close() })
	err := c.handshake(ctx, cfg)
	if !stop() {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, err
	}
	if err := c.setPixelFormat(); err != nil {
		return nil, err
	}
	if err := c.setEncodings(encZRLE, encHextile, encCopyRect, encRaw, encDesktopSize, encLastRect); err != nil {
		return nil, err
	}
	return c, c.Request(false)
}

func (c *Client) read(v any) error { return binary.Read(c.r, binary.BigEndian, v) }

func (c *Client) readBytes(n int) ([]byte, error) {
	if n < 0 || n > 64<<20 {
		return nil, fmt.Errorf("the server sent %d bytes at once", n)
	}
	b := make([]byte, n)
	_, err := io.ReadFull(c.r, b)
	return b, err
}

func (c *Client) write(b []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_ = c.nc.SetWriteDeadline(time.Now().Add(30 * time.Second))
	_, err := c.nc.Write(b)
	return err
}

// reason reads a failure text (u32 length, text).
func (c *Client) reason() string {
	var n uint32
	if c.read(&n) != nil || n > 4096 {
		return ""
	}
	b, err := c.readBytes(int(n))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func (c *Client) handshake(ctx context.Context, cfg Config) error {
	v, err := c.readBytes(12)
	if err != nil {
		return fmt.Errorf("no answer from a VNC server: %w", err)
	}
	var major, minor int
	if _, err := fmt.Sscanf(string(v), "RFB %03d.%03d\n", &major, &minor); err != nil || major != 3 {
		return fmt.Errorf("not a VNC server (it said %q)", strings.TrimSpace(string(v)))
	}
	switch {
	case minor >= 8: // 3.8, and Apple's 3.889
		minor = 8
	case minor == 7:
	default:
		minor = 3
	}
	c.Version = "3." + strconv.Itoa(minor)
	if err := c.write([]byte(fmt.Sprintf("RFB 003.%03d\n", minor))); err != nil {
		return err
	}

	// Which ways to log in the server offers.
	var offered []byte
	if minor == 3 {
		var t uint32
		if err := c.read(&t); err != nil {
			return err
		}
		if t == secInvalid {
			return fmt.Errorf("the VNC server refused the connection: %s", c.reason())
		}
		offered = []byte{byte(t)}
	} else {
		var n uint8
		if err := c.read(&n); err != nil {
			return err
		}
		if n == 0 {
			return fmt.Errorf("the VNC server refused the connection: %s", c.reason())
		}
		if offered, err = c.readBytes(int(n)); err != nil {
			return err
		}
	}
	order := []byte{secNone, secVNC, secTight, secARD}
	if cfg.Certificate != nil && !cfg.NoVeNCrypt {
		order = append([]byte{secVeN}, order...) // encrypted first
	}
	pick := byte(0)
	for _, want := range order {
		for _, o := range offered {
			if o == want && pick == 0 {
				pick = want
			}
		}
	}
	if pick == 0 {
		var names []string
		for _, o := range offered {
			names = append(names, secName(o))
		}
		return fmt.Errorf("the VNC server offers no login YACM knows (%s): %s", strings.Join(names, ", "), securityHint(offered))
	}
	if minor >= 7 {
		if err := c.write([]byte{pick}); err != nil {
			return err
		}
	}
	c.Auth = secName(pick)
	switch pick {
	case secVeN:
		if err := c.veNCrypt(ctx, cfg); err != nil {
			return err
		}
	case secVNC:
		if err := c.vncAuth(ctx, cfg); err != nil {
			return err
		}
	case secARD:
		if err := c.ardAuth(ctx, cfg); err != nil {
			return err
		}
	}
	tightNone := false
	if pick == secTight {
		var err error
		if tightNone, err = c.tightAuth(ctx, cfg); err != nil {
			return err
		}
	}
	// The result: always in 3.8, after a login in 3.3 and 3.7.
	if (pick != secNone && !tightNone) || minor == 8 {
		var res uint32
		if err := c.read(&res); err != nil {
			return err
		}
		if res != 0 {
			msg := ""
			if minor == 8 {
				msg = c.reason()
			}
			if msg != "" {
				return fmt.Errorf("%w: %s", ErrAuth, msg)
			}
			return ErrAuth
		}
	}

	shared := byte(1)
	if cfg.Exclusive {
		shared = 0
	}
	if err := c.write([]byte{shared}); err != nil {
		return err
	}
	var init struct {
		W, H uint16
		PF   [16]byte
		N    uint32
	}
	if err := c.read(&init); err != nil {
		return err
	}
	name, err := c.readBytes(int(min(init.N, 4096)))
	if err != nil {
		return err
	}
	c.Name = strings.TrimSpace(string(name))
	if c.tight {
		// TightVNC's interaction capabilities: message types and encodings
		// it knows, 16 bytes each. YACM does not use them.
		var caps struct{ Server, Client, Encodings, Pad uint16 }
		if err := c.read(&caps); err != nil {
			return err
		}
		n := int(caps.Server) + int(caps.Client) + int(caps.Encodings)
		if n > 1024 {
			return fmt.Errorf("TightVNC: %d capabilities", n)
		}
		if _, err := c.readBytes(n * 16); err != nil {
			return err
		}
	}
	c.resize(int(init.W), int(init.H))
	return nil
}

// tightAuth is TightVNC's security type: tunnels (YACM takes none), then
// the logins on offer, of which YACM takes the VNC password or none. It
// tells whether the login was "none".
func (c *Client) tightAuth(ctx context.Context, cfg Config) (bool, error) {
	// A capability: code, vendor (4 bytes) and signature (8 bytes).
	type capability struct {
		code      uint32
		signature string // vendor and signature: "STDVVNCAUTH_"
	}
	caps := func() ([]capability, error) {
		var n uint32
		if err := c.read(&n); err != nil {
			return nil, err
		}
		if n > 64 {
			return nil, fmt.Errorf("TightVNC: %d capabilities", n)
		}
		b, err := c.readBytes(int(n) * 16)
		if err != nil {
			return nil, err
		}
		list := make([]capability, n)
		for i := range list {
			list[i] = capability{binary.BigEndian.Uint32(b[i*16:]), string(b[i*16+4 : i*16+16])}
		}
		return list, nil
	}
	show := func(list []capability) string {
		var parts []string
		for _, l := range list {
			parts = append(parts, fmt.Sprintf("%d %q", l.code, l.signature))
		}
		return strings.Join(parts, ", ")
	}
	tunnels, err := caps()
	if err != nil {
		return false, err
	}
	if len(tunnels) > 0 {
		if err := c.write(binary.BigEndian.AppendUint32(nil, 0)); err != nil { // NOTUNNEL
			return false, err
		}
	}
	logins, err := caps()
	if err != nil {
		return false, err
	}
	c.tight = true
	if len(logins) == 0 {
		c.Auth = "Tight, no password"
		return true, nil
	}
	// The VNC password first, then none. A login is known by its standard
	// code or by its signature, and the server's own code is sent back.
	var pick *capability
	for _, want := range []struct {
		code uint32
		sig  string
	}{{2, "VNCAUTH_"}, {1, "NOAUTH__"}} {
		for i := range logins {
			if l := &logins[i]; pick == nil && (l.code == want.code || strings.HasSuffix(l.signature, want.sig)) {
				pick = l
			}
		}
	}
	if pick == nil {
		for _, l := range logins {
			// TightVNC 4's password login (SRP-6a, closed and not published).
			if strings.HasSuffix(l.signature, "SRP6DUAL") {
				return false, errors.New("the TightVNC server asks for the new password login of TightVNC 4 (SRP-6a), which only TightVNC Viewer speaks: give TightVNC Server a traditional VNC password")
			}
		}
		msg := fmt.Sprintf("the TightVNC server offers no login YACM knows (%s)", show(logins))
		if len(tunnels) > 0 {
			msg += fmt.Sprintf(", tunnels %s", show(tunnels))
		}
		return false, errors.New(msg + ": set it to a VNC password")
	}
	if err := c.write(binary.BigEndian.AppendUint32(nil, pick.code)); err != nil {
		return false, err
	}
	if pick.code == 1 || strings.HasSuffix(pick.signature, "NOAUTH__") {
		c.Auth = "Tight, no password"
		return false, nil
	}
	c.Auth = "Tight, VNC password"
	return false, c.vncAuth(ctx, cfg)
}

// securityHint says what to change on a server whose logins YACM does not
// know: UltraVNC's encryption plugin or MS Logon, or something else.
func securityHint(offered []byte) string {
	for _, o := range offered {
		switch o {
		case 114, 115:
			return "UltraVNC's encryption plugin (SecureVNC) is on, which only UltraVNC Viewer speaks: turn it off in the UltraVNC server settings, set a VNC password and restart the UltraVNC service"
		}
	}
	for _, o := range offered {
		switch o {
		case 112, 113:
			return "UltraVNC asks for a Windows login (MS Logon): turn off Require MS Logon in the UltraVNC server settings, set a VNC password and restart the UltraVNC service"
		}
	}
	return "set it to a VNC password"
}

func secName(t byte) string {
	switch t {
	case secNone:
		return "no password"
	case secVNC:
		return "VNC password"
	case secARD:
		return "Apple Remote Desktop"
	case 5, 6:
		return "RA2 (RealVNC)"
	case 16:
		return "Tight"
	case 17:
		return "UltraVNC"
	case 112, 113:
		return "UltraVNC MS Logon"
	case 114, 115:
		return "UltraVNC encryption plugin"
	case 116, 117:
		return "UltraVNC extras"
	case 18:
		return "TLS"
	case 19:
		return "VeNCrypt"
	}
	return "type " + strconv.Itoa(int(t))
}

func (c *Client) credentials(ctx context.Context, cfg Config, needUser bool) (string, string, error) {
	if cfg.Credentials == nil {
		return "", "", errors.New("the VNC server wants a password")
	}
	return cfg.Credentials(ctx, needUser)
}

// setPixelFormat asks for 32-bit true colour laid out as R, G, B, X bytes.
func (c *Client) setPixelFormat() error {
	b := []byte{0, 0, 0, 0,
		32, 24, 0, 1, // bits per pixel, depth, big endian, true colour
		0, 255, 0, 255, 0, 255, // red, green, blue max
		0, 8, 16, // red, green, blue shift
		0, 0, 0}
	return c.write(b)
}

func (c *Client) setEncodings(encs ...int32) error {
	b := make([]byte, 4, 4+4*len(encs))
	b[0] = 2
	binary.BigEndian.PutUint16(b[2:], uint16(len(encs)))
	for _, e := range encs {
		b = binary.BigEndian.AppendUint32(b, uint32(e))
	}
	return c.write(b)
}

// Request asks for the screen (incremental: only what changes).
func (c *Client) Request(incremental bool) error {
	c.mu.Lock()
	w, h := c.width, c.height
	c.mu.Unlock()
	b := []byte{3, 0, 0, 0, 0, 0, 0, 0, 0, 0}
	if incremental {
		b[1] = 1
	}
	binary.BigEndian.PutUint16(b[6:], uint16(w))
	binary.BigEndian.PutUint16(b[8:], uint16(h))
	return c.write(b)
}

// Pointer moves the pointer; buttons is a bit mask (1 left, 2 middle,
// 4 right, 8 and 16 the wheel up and down).
func (c *Client) Pointer(x, y int, buttons uint8) error {
	b := []byte{5, buttons, 0, 0, 0, 0}
	binary.BigEndian.PutUint16(b[2:], uint16(clamp(x, 0, 65535)))
	binary.BigEndian.PutUint16(b[4:], uint16(clamp(y, 0, 65535)))
	return c.write(b)
}

// Key presses (down) or releases an X11 keysym.
func (c *Client) Key(keysym uint32, down bool) error {
	b := []byte{4, 0, 0, 0, 0, 0, 0, 0}
	if down {
		b[1] = 1
	}
	binary.BigEndian.PutUint32(b[4:], keysym)
	return c.write(b)
}

// CutText puts text on the server's clipboard (Latin-1; other characters
// become "?").
func (c *Client) CutText(s string) error {
	text := make([]byte, 0, len(s))
	for _, r := range s {
		if r > 255 {
			r = '?'
		}
		text = append(text, byte(r))
	}
	b := make([]byte, 8, 8+len(text))
	b[0] = 6
	binary.BigEndian.PutUint32(b[4:], uint32(len(text)))
	return c.write(append(b, text...))
}

// Close ends the connection.
func (c *Client) Close() error { return c.nc.Close() }

// Size is the size of the screen.
func (c *Client) Size() (int, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.width, c.height
}

// Picture copies part of the screen.
func (c *Client) Picture(r image.Rectangle) *image.RGBA {
	c.mu.Lock()
	defer c.mu.Unlock()
	r = r.Intersect(image.Rect(0, 0, c.width, c.height))
	img := image.NewRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
	for y := 0; y < r.Dy(); y++ {
		src := ((r.Min.Y+y)*c.width + r.Min.X) * 4
		copy(img.Pix[y*img.Stride:y*img.Stride+r.Dx()*4], c.fb[src:src+r.Dx()*4])
	}
	return img
}

func (c *Client) resize(w, h int) {
	c.mu.Lock()
	c.width, c.height = w, h
	c.fb = make([]byte, w*h*4)
	for i := 3; i < len(c.fb); i += 4 {
		c.fb[i] = 255
	}
	c.mu.Unlock()
	if c.OnResize != nil {
		c.OnResize(w, h)
	}
}

func clamp(v, lo, hi int) int { return max(lo, min(v, hi)) }

// Run reads what the server sends until the connection ends, and asks for
// the next update after each one.
func (c *Client) Run() error {
	for {
		t, err := c.r.ReadByte()
		if err != nil {
			return err
		}
		switch t {
		case 0:
			rects, err := c.update()
			if err != nil {
				return err
			}
			if len(rects) > 0 && c.OnUpdate != nil {
				c.OnUpdate(rects)
			}
			if err := c.Request(true); err != nil {
				return err
			}
		case 1: // colour map: not used with true colour
			var m struct {
				_     uint8
				First uint16
				N     uint16
			}
			if err := c.read(&m); err != nil {
				return err
			}
			if _, err := c.readBytes(int(m.N) * 6); err != nil {
				return err
			}
		case 2:
			if c.OnBell != nil {
				c.OnBell()
			}
		case 3:
			if _, err := c.readBytes(3); err != nil {
				return err
			}
			var n uint32
			if err := c.read(&n); err != nil {
				return err
			}
			b, err := c.readBytes(int(n))
			if err != nil {
				return err
			}
			if c.OnCutText != nil {
				r := make([]rune, len(b))
				for i, x := range b {
					r[i] = rune(x) // Latin-1
				}
				c.OnCutText(string(r))
			}
		default:
			return fmt.Errorf("the VNC server sent message type %d, which YACM does not know", t)
		}
	}
}

func (c *Client) update() ([]image.Rectangle, error) {
	var hdr struct {
		_ uint8
		N uint16
	}
	if err := c.read(&hdr); err != nil {
		return nil, err
	}
	var dirty []image.Rectangle
	for i := 0; i < int(hdr.N); i++ {
		var r struct {
			X, Y, W, H uint16
			Enc        int32
		}
		if err := c.read(&r); err != nil {
			return nil, err
		}
		rect := image.Rect(int(r.X), int(r.Y), int(r.X)+int(r.W), int(r.Y)+int(r.H))
		switch r.Enc {
		case encLastRect:
			return dirty, nil
		case encDesktopSize:
			c.resize(int(r.W), int(r.H))
			dirty = append(dirty, image.Rect(0, 0, int(r.W), int(r.H)))
			continue
		}
		c.mu.Lock()
		inside := rect.In(image.Rect(0, 0, c.width, c.height))
		c.mu.Unlock()
		if !inside {
			return nil, fmt.Errorf("the VNC server drew outside the screen (%v)", rect)
		}
		var err error
		switch r.Enc {
		case encRaw:
			err = c.raw(rect)
		case encCopyRect:
			err = c.copyRect(rect)
		case encHextile:
			err = c.hextile(rect)
		case encZRLE:
			err = c.zrle(rect)
		default:
			err = fmt.Errorf("the VNC server sent encoding %d, which YACM did not ask for", r.Enc)
		}
		if err != nil {
			return nil, err
		}
		if !rect.Empty() {
			dirty = append(dirty, rect)
		}
	}
	return dirty, nil
}

// fill paints a rectangle in one colour (RGBA bytes).
func (c *Client) fill(r image.Rectangle, px [4]byte) {
	for y := r.Min.Y; y < r.Max.Y; y++ {
		row := (y*c.width + r.Min.X) * 4
		for x := 0; x < r.Dx(); x++ {
			copy(c.fb[row+x*4:], px[:])
		}
	}
}

// pixel turns R, G, B, X bytes into an opaque RGBA pixel.
func pixel(b []byte) [4]byte { return [4]byte{b[0], b[1], b[2], 255} }

func (c *Client) raw(r image.Rectangle) error {
	b, err := c.readBytes(r.Dx() * r.Dy() * 4)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for y := 0; y < r.Dy(); y++ {
		row := ((r.Min.Y+y)*c.width + r.Min.X) * 4
		src := b[y*r.Dx()*4 : (y+1)*r.Dx()*4]
		copy(c.fb[row:], src)
		for x := 3; x < len(src); x += 4 {
			c.fb[row+x] = 255
		}
	}
	return nil
}

func (c *Client) copyRect(r image.Rectangle) error {
	var src struct{ X, Y uint16 }
	if err := c.read(&src); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	from := image.Rect(int(src.X), int(src.Y), int(src.X)+r.Dx(), int(src.Y)+r.Dy())
	if !from.In(image.Rect(0, 0, c.width, c.height)) {
		return errors.New("the VNC server copied from outside the screen")
	}
	tmp := make([]byte, r.Dx()*r.Dy()*4)
	for y := 0; y < r.Dy(); y++ {
		s := ((from.Min.Y+y)*c.width + from.Min.X) * 4
		copy(tmp[y*r.Dx()*4:], c.fb[s:s+r.Dx()*4])
	}
	for y := 0; y < r.Dy(); y++ {
		d := ((r.Min.Y+y)*c.width + r.Min.X) * 4
		copy(c.fb[d:], tmp[y*r.Dx()*4:(y+1)*r.Dx()*4])
	}
	return nil
}

func (c *Client) hextile(r image.Rectangle) error {
	var bg, fg [4]byte
	for ty := r.Min.Y; ty < r.Max.Y; ty += 16 {
		for tx := r.Min.X; tx < r.Max.X; tx += 16 {
			tile := image.Rect(tx, ty, min(tx+16, r.Max.X), min(ty+16, r.Max.Y))
			mask, err := c.r.ReadByte()
			if err != nil {
				return err
			}
			if mask&1 != 0 { // raw
				if err := c.raw(tile); err != nil {
					return err
				}
				continue
			}
			if mask&2 != 0 {
				b, err := c.readBytes(4)
				if err != nil {
					return err
				}
				bg = pixel(b)
			}
			if mask&4 != 0 {
				b, err := c.readBytes(4)
				if err != nil {
					return err
				}
				fg = pixel(b)
			}
			c.mu.Lock()
			c.fill(tile, bg)
			c.mu.Unlock()
			if mask&8 == 0 {
				continue
			}
			n, err := c.r.ReadByte()
			if err != nil {
				return err
			}
			coloured := mask&16 != 0
			for i := 0; i < int(n); i++ {
				col := fg
				if coloured {
					b, err := c.readBytes(4)
					if err != nil {
						return err
					}
					col = pixel(b)
				}
				xy, err := c.readBytes(2)
				if err != nil {
					return err
				}
				sub := image.Rect(int(xy[0]>>4), int(xy[0]&15), int(xy[0]>>4)+int(xy[1]>>4)+1, int(xy[0]&15)+int(xy[1]&15)+1).Add(tile.Min).Intersect(tile)
				c.mu.Lock()
				c.fill(sub, col)
				c.mu.Unlock()
			}
		}
	}
	return nil
}

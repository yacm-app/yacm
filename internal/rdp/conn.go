// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

// Package rdp is a Remote Desktop (RDP) client: TLS or Network Level
// Authentication (CredSSP with NTLMv2), the screen as bitmaps (interleaved
// RLE, 15, 16 and 24 bits), the mouse pointer, keys as scan codes and
// Unicode, and the clipboard as text. It keeps the screen in memory (RGBA)
// and says which parts changed. The connection sequence follows
// [MS-RDPBCGR] section 1.3.1.1.
package rdp

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"io"
	"net"
	"strings"
	"sync"
	"time"
)

// Config is how to connect.
type Config struct {
	Width, Height  int
	KeyboardLayout uint32 // a Windows keyboard layout, 0x409 when 0
	ClientName     string
	Clipboard      bool

	// Certificate decides whether the server's TLS certificate is trusted.
	Certificate func(cert *x509.Certificate) error
	// Credentials gives the user (DOMAIN\user or user@domain) and the
	// password. nla says the server checks them before the desktop shows
	// (Network Level Authentication): then both are needed. Without it an
	// empty password brings the Windows login screen.
	Credentials func(ctx context.Context, nla bool) (user, password string, err error)
	// LogonScreen asks for TLS without NLA and sends no password: the user
	// logs in on the Windows login screen (the user name, if any, is filled
	// in). Microsoft Entra ID accounts need it from computers outside the
	// organization: Windows takes their password with NLA only from
	// computers joined to the same tenant.
	LogonScreen bool
}

// Security protocols of the negotiation.
const (
	protoRDP    = 0
	protoSSL    = 1
	protoHybrid = 2
)

// ErrAuth is a refused login.
var ErrAuth = errors.New("the RDP server refused the login")

// Client is one RDP connection.
type Client struct {
	cfg  Config
	nc   net.Conn
	conn net.Conn // TLS on top of nc
	r    *bufio.Reader
	wmu  sync.Mutex

	Protocol string // "NLA", "TLS"
	Version  string

	userID      uint16
	ioChannel   uint16
	clipChannel uint16
	shareID     uint32
	bpp         int

	mu     sync.Mutex
	width  int
	height int
	fb     []byte

	frag     []byte // fast-path fragments
	chanBuf  map[uint16][]byte
	pointers map[uint16]*Cursor
	buttons  int
	errInfo  uint32
	clip     *clipboard

	// OnUpdate is told which parts changed.
	OnUpdate func(rects []image.Rectangle)
	// OnResize is told the new size of the screen.
	OnResize func(w, h int)
	// OnCursor gets the shape of the mouse pointer: nil for the default
	// arrow, an empty Cursor to hide it.
	OnCursor func(c *Cursor)
	// OnClipboard gets text copied on the remote desktop.
	OnClipboard func(text string)
}

// Cursor is a mouse pointer shape.
type Cursor struct {
	Image        *image.RGBA // nil: hidden
	HotX, HotY   int
	cacheIndex   uint16
	cacheIndexOk bool
}

// Connect connects on nc (TCP to the server, port 3389) and logs in.
func Connect(ctx context.Context, nc net.Conn, cfg Config) (*Client, error) {
	if cfg.Width < 200 || cfg.Height < 200 || cfg.Width > 8192 || cfg.Height > 8192 {
		cfg.Width, cfg.Height = 1024, 768
	}
	cfg.Width &^= 3 // a multiple of 4, as Windows likes
	if cfg.KeyboardLayout == 0 {
		cfg.KeyboardLayout = 0x409
	}
	c := &Client{cfg: cfg, nc: nc, conn: nc, r: bufio.NewReaderSize(nc, 64<<10), chanBuf: map[uint16][]byte{}, pointers: map[uint16]*Cursor{}}
	stop := context.AfterFunc(ctx, func() { nc.Close() })
	err := c.connect(ctx)
	if !stop() {
		return nil, ctx.Err()
	}
	if err != nil {
		nc.Close()
		return nil, err
	}
	return c, nil
}

func (c *Client) connect(ctx context.Context) error {
	// 1. X.224 connection request with the security protocols we speak.
	want := uint32(protoSSL | protoHybrid)
	if c.cfg.LogonScreen {
		want = protoSSL
	}
	selected, err := c.negotiate(want)
	if err != nil {
		return err
	}
	// 2. TLS, and CredSSP for NLA.
	tc := tls.Client(c.nc, &tls.Config{
		InsecureSkipVerify: true, // checked below, by the caller (servers use their own certificates)
		MinVersion:         tls.VersionTLS12,
	})
	if err := tc.HandshakeContext(ctx); err != nil {
		return fmt.Errorf("TLS with the RDP server: %w", err)
	}
	cs := tc.ConnectionState()
	if len(cs.PeerCertificates) == 0 {
		return errors.New("the RDP server sent no certificate")
	}
	cert := cs.PeerCertificates[0]
	if c.cfg.Certificate != nil {
		if err := c.cfg.Certificate(cert); err != nil {
			return err
		}
	}
	c.conn = tc
	c.r = bufio.NewReaderSize(tc, 64<<10)
	user, pass, err := c.cfg.Credentials(ctx, selected == protoHybrid)
	if err != nil {
		return err
	}
	if c.cfg.LogonScreen {
		pass = ""
	}
	if selected == protoHybrid {
		c.Protocol = "NLA"
		if err := c.credSSP(ctx, cert, user, pass); err != nil {
			return err
		}
	} else {
		c.Protocol = "TLS"
	}
	// 3. MCS: the basic settings, channels.
	if err := c.mcsConnect(selected); err != nil {
		return err
	}
	// 4. Who we are, the licence, the capabilities.
	if err := c.sendInfo(user, pass); err != nil {
		return err
	}
	if err := c.licence(cert, user); err != nil {
		return err
	}
	return c.activate()
}

// ---- TPKT, X.224 ----

func (c *Client) write(b []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_ = c.conn.SetWriteDeadline(time.Now().Add(30 * time.Second))
	_, err := c.conn.Write(b)
	return err
}

// tpkt wraps an X.224 data unit.
func tpkt(x224 []byte) []byte {
	b := []byte{3, 0, 0, 0}
	binary.BigEndian.PutUint16(b[2:], uint16(4+len(x224)))
	return append(b, x224...)
}

// readTPKT reads one TPKT unit (after its first byte, 3).
func (c *Client) readTPKT() ([]byte, error) {
	var h [3]byte
	if _, err := io.ReadFull(c.r, h[:]); err != nil {
		return nil, err
	}
	n := int(binary.BigEndian.Uint16(h[1:]))
	if n < 7 {
		return nil, fmt.Errorf("RDP: bad packet length %d", n)
	}
	b := make([]byte, n-4)
	_, err := io.ReadFull(c.r, b)
	return b, err
}

func (c *Client) negotiate(want uint32) (uint32, error) {
	cookie := []byte("Cookie: mstshash=yacm\r\n")
	neg := []byte{1, 0, 8, 0, 0, 0, 0, 0}
	binary.LittleEndian.PutUint32(neg[4:], want)
	x := append([]byte{0, 0xe0, 0, 0, 0, 0, 0}, cookie...)
	x = append(x, neg...)
	x[0] = byte(len(x) - 1)
	if err := c.write(tpkt(x)); err != nil {
		return 0, err
	}
	first, err := c.r.ReadByte()
	if err != nil {
		return 0, fmt.Errorf("no answer from an RDP server: %w", err)
	}
	if first != 3 {
		return 0, errors.New("not an RDP server")
	}
	b, err := c.readTPKT()
	if err != nil {
		return 0, err
	}
	if len(b) < 7 || b[1]&0xf0 != 0xd0 {
		return 0, errors.New("not an RDP server (no connection confirm)")
	}
	rest := b[7:]
	if len(rest) < 8 {
		return 0, errors.New("the RDP server only speaks the old RDP security, which YACM does not support: turn on TLS or Network Level Authentication on it")
	}
	switch rest[0] {
	case 2:
		sel := binary.LittleEndian.Uint32(rest[4:])
		if sel != protoSSL && sel != protoHybrid {
			return 0, fmt.Errorf("the RDP server chose security protocol %d, which YACM does not support", sel)
		}
		return sel, nil
	case 3:
		switch binary.LittleEndian.Uint32(rest[4:]) {
		case 1:
			return 0, errors.New("the RDP server wants TLS but has none set up")
		case 2:
			return 0, errors.New("the RDP server only speaks the old RDP security, which YACM does not support: turn on TLS or Network Level Authentication on it")
		case 3:
			return 0, errors.New("the RDP server has no certificate for TLS")
		case 5:
			if want == protoSSL {
				return 0, errors.New("the RDP server wants Network Level Authentication, so its login screen cannot be used: set Sign-in to Automatic, or turn off NLA on the server")
			}
			return 0, errors.New("the RDP server wants Network Level Authentication")
		case 6:
			return 0, errors.New("the RDP server wants TLS with a client certificate, which YACM does not support")
		default:
			return 0, fmt.Errorf("the RDP server refused the security negotiation (code %d)", binary.LittleEndian.Uint32(rest[4:]))
		}
	}
	return 0, errors.New("RDP: unknown negotiation answer")
}

// ---- MCS (T.125) and GCC (T.124) ----

func berLen(n int) []byte {
	switch {
	case n < 0x80:
		return []byte{byte(n)}
	case n < 0x100:
		return []byte{0x81, byte(n)}
	default:
		return []byte{0x82, byte(n >> 8), byte(n)}
	}
}

func berInt(v int) []byte {
	switch {
	case v < 0x80:
		return []byte{2, 1, byte(v)}
	case v < 0x8000:
		return []byte{2, 2, byte(v >> 8), byte(v)}
	default:
		return []byte{2, 4, byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)}
	}
}

func berSeq(tag byte, parts ...[]byte) []byte {
	body := bytes.Join(parts, nil)
	return append(append([]byte{tag}, berLen(len(body))...), body...)
}

func domainParams(v ...int) []byte {
	var parts [][]byte
	for _, x := range v {
		parts = append(parts, berInt(x))
	}
	return berSeq(0x30, parts...)
}

func perLen(n int) []byte {
	if n < 0x80 {
		return []byte{byte(n)}
	}
	return []byte{0x80 | byte(n>>8), byte(n)}
}

func le16(v int) []byte { return binary.LittleEndian.AppendUint16(nil, uint16(v)) }
func le32(v uint32) []byte {
	return binary.LittleEndian.AppendUint32(nil, v)
}

// clientData is the GCC user data: core, security and network blocks.
func (c *Client) clientData(selected uint32) []byte {
	name := make([]byte, 32)
	n := c.cfg.ClientName
	if n == "" {
		n = "YACM"
	}
	if len(n) > 15 {
		n = n[:15]
	}
	copy(name, utf16le(n))
	core := bytes.Join([][]byte{
		le32(0x00080004), le16(c.cfg.Width), le16(c.cfg.Height),
		le16(0xca01), le16(0xaa03), le32(c.cfg.KeyboardLayout), le32(2600), name,
		le32(4), le32(0), le32(12), make([]byte, 64),
		le16(0xca01), le16(1), le32(0),
		le16(24),     // high colour depth
		le16(0x0007), // 24, 16 and 15 bits supported
		le16(0x0001), // error info PDUs supported
		make([]byte, 64), {0, 0}, le32(selected),
	}, nil)
	block := func(t int, b []byte) []byte { return append(append(le16(t), le16(4+len(b))...), b...) }
	out := block(0xc001, core)
	out = append(out, block(0xc002, append(le32(0), le32(0)...))...)
	if c.cfg.Clipboard {
		ch := make([]byte, 12)
		copy(ch, "cliprdr")
		binary.LittleEndian.PutUint32(ch[8:], 0xc0a00000)
		out = append(out, block(0xc003, append(le32(1), ch...))...)
	}
	return out
}

func (c *Client) mcsConnect(selected uint32) error {
	ud := c.clientData(selected)
	gcc := []byte{0, 5, 0, 0x14, 0x7c, 0, 1}
	gcc = append(gcc, perLen(len(ud)+14)...)
	gcc = append(gcc, 0, 8, 0, 0x10, 0, 1, 0xc0, 0, 'D', 'u', 'c', 'a')
	gcc = append(gcc, perLen(len(ud))...)
	gcc = append(gcc, ud...)
	ci := berSeq(0x65, // the tag is two bytes: 7f 65
		[]byte{4, 1, 1}, []byte{4, 1, 1}, []byte{1, 1, 0xff},
		domainParams(34, 2, 0, 1, 0, 1, 65535, 2),
		domainParams(1, 1, 1, 1, 0, 1, 1056, 2),
		domainParams(65535, 64535, 65535, 1, 0, 1, 65535, 2),
		append(append([]byte{4}, berLen(len(gcc))...), gcc...))
	ci = append([]byte{0x7f}, ci...)
	if err := c.write(tpkt(append([]byte{2, 0xf0, 0x80}, ci...))); err != nil {
		return err
	}
	b, err := c.readX224()
	if err != nil {
		return err
	}
	if len(b) < 4 || b[0] != 0x7f || b[1] != 0x66 {
		return errors.New("RDP: no MCS connect response")
	}
	at := bytes.Index(b, []byte("McDn"))
	if at < 0 {
		return errors.New("RDP: no server data in the MCS response")
	}
	// The result (an ENUMERATED after the length).
	if i := bytes.Index(b[:at], []byte{0x0a, 0x01}); i >= 0 && i+2 < len(b) && b[i+2] != 0 {
		return fmt.Errorf("the RDP server refused the MCS connection (result %d)", b[i+2])
	}
	p := b[at+4:]
	if len(p) < 1 {
		return errors.New("RDP: short server data")
	}
	if p[0]&0x80 != 0 {
		p = p[2:]
	} else {
		p = p[1:]
	}
	for len(p) >= 4 {
		t := binary.LittleEndian.Uint16(p)
		l := int(binary.LittleEndian.Uint16(p[2:]))
		if l < 4 || l > len(p) {
			break
		}
		d := p[4:l]
		switch t {
		case 0x0c01:
			if len(d) >= 4 {
				v := binary.LittleEndian.Uint32(d)
				c.Version = fmt.Sprintf("%d.%d", v>>16, v&0xffff)
				if v == 0x00080004 {
					c.Version = "5+"
				}
			}
		case 0x0c03:
			if len(d) >= 4 {
				c.ioChannel = binary.LittleEndian.Uint16(d)
				n := int(binary.LittleEndian.Uint16(d[2:]))
				if n >= 1 && len(d) >= 6 && c.cfg.Clipboard {
					c.clipChannel = binary.LittleEndian.Uint16(d[4:])
				}
			}
		}
		p = p[l:]
	}
	if c.ioChannel == 0 {
		return errors.New("RDP: the server gave no I/O channel")
	}
	// Erect domain, attach user, join the channels.
	if err := c.write(tpkt([]byte{2, 0xf0, 0x80, 0x04, 1, 0, 1, 0})); err != nil {
		return err
	}
	if err := c.write(tpkt([]byte{2, 0xf0, 0x80, 0x28})); err != nil {
		return err
	}
	b, err = c.readX224()
	if err != nil {
		return err
	}
	if len(b) < 4 || b[0]>>2 != 11 || b[1] != 0 {
		return errors.New("the RDP server refused to attach the user")
	}
	c.userID = 1001 + binary.BigEndian.Uint16(b[2:])
	chans := []uint16{c.userID, c.ioChannel}
	if c.clipChannel != 0 {
		chans = append(chans, c.clipChannel)
	}
	for _, ch := range chans {
		req := []byte{2, 0xf0, 0x80, 0x38, 0, 0, 0, 0}
		binary.BigEndian.PutUint16(req[4:], c.userID-1001)
		binary.BigEndian.PutUint16(req[6:], ch)
		if err := c.write(tpkt(req)); err != nil {
			return err
		}
		b, err := c.readX224()
		if err != nil {
			return err
		}
		if len(b) < 2 || b[0]>>2 != 15 || b[1] != 0 {
			if ch == c.clipChannel {
				c.clipChannel = 0
				continue
			}
			return fmt.Errorf("the RDP server refused to join channel %d", ch)
		}
	}
	if c.clipChannel != 0 {
		c.clip = &clipboard{}
	}
	return nil
}

// readX224 reads a TPKT with an X.224 data unit and returns what is in it.
func (c *Client) readX224() ([]byte, error) {
	first, err := c.r.ReadByte()
	if err != nil {
		return nil, err
	}
	if first != 3 {
		return nil, errors.New("RDP: unexpected fast-path data during the connection")
	}
	b, err := c.readTPKT()
	if err != nil {
		return nil, err
	}
	if len(b) < 3 || b[1] != 0xf0 {
		return nil, errors.New("RDP: not an X.224 data unit")
	}
	return b[3:], nil
}

// sendMCS sends data on a channel.
func (c *Client) sendMCS(channel uint16, data []byte) error {
	h := []byte{2, 0xf0, 0x80, 0x64, 0, 0, 0, 0, 0x70}
	binary.BigEndian.PutUint16(h[4:], c.userID-1001)
	binary.BigEndian.PutUint16(h[6:], channel)
	h = append(h, perLen(len(data))...)
	return c.write(tpkt(append(h, data...)))
}

// readMCS reads one Send Data Indication. A disconnect ultimatum is an
// error.
func (c *Client) readMCS() (uint16, []byte, error) {
	b, err := c.readX224()
	if err != nil {
		return 0, nil, err
	}
	return c.parseMCS(b)
}

func (c *Client) parseMCS(b []byte) (uint16, []byte, error) {
	if len(b) < 1 {
		return 0, nil, errors.New("RDP: empty MCS unit")
	}
	switch b[0] >> 2 {
	case 26: // send data indication
		if len(b) < 7 {
			return 0, nil, errors.New("RDP: short MCS data")
		}
		ch := binary.BigEndian.Uint16(b[3:])
		p := b[6:]
		n := int(p[0])
		if p[0]&0x80 != 0 {
			if len(p) < 2 {
				return 0, nil, errors.New("RDP: short MCS data")
			}
			n = int(binary.BigEndian.Uint16(p) & 0x7fff)
			p = p[2:]
		} else {
			p = p[1:]
		}
		if n > len(p) {
			return 0, nil, errors.New("RDP: MCS data longer than its packet")
		}
		return ch, p[:n], nil
	case 8: // disconnect provider ultimatum
		return 0, nil, c.closedError()
	}
	return 0, nil, nil
}

func (c *Client) closedError() error {
	if c.errInfo != 0 {
		return errors.New(errInfoText(c.errInfo))
	}
	return io.EOF
}

// ---- Client info, licence ----

func (c *Client) sendInfo(user, pass string) error {
	u, domain := infoUser(user)
	const (
		infoMouse          = 0x1
		infoDisableCAD     = 0x2
		infoAutologon      = 0x8
		infoUnicode        = 0x10
		infoMaximizeShell  = 0x20
		infoLogonNotify    = 0x40
		infoEnableWinKey   = 0x100
		infoMouseHasWheel  = 0x20000
		infoNoAudioPlaying = 0x80000
	)
	flags := uint32(infoMouse | infoDisableCAD | infoUnicode | infoMaximizeShell | infoLogonNotify | infoEnableWinKey | infoMouseHasWheel | infoNoAudioPlaying)
	if pass != "" {
		flags |= infoAutologon
	}
	z := func(s string) []byte { return append(utf16le(s), 0, 0) }
	d, us, p := z(domain), z(u), z(pass)
	b := bytes.Join([][]byte{
		le32(0x0040), // security header: SEC_INFO_PKT
		le32(0), le32(flags),
		le16(len(d) - 2), le16(len(us) - 2), le16(len(p) - 2), le16(0), le16(0),
		d, us, p, {0, 0}, {0, 0},
		// Extended info.
		le16(2), le16(len(z("0.0.0.0"))), z("0.0.0.0"),
		le16(len(z(`C:\`))), z(`C:\`),
		make([]byte, 172), // time zone
		le32(0),
		le32(0x01 | 0x02 | 0x04 | 0x20 | 0x80), // no wallpaper, window drag, menu animations, cursor shadow; font smoothing
		le16(0),
	}, nil)
	return c.sendMCS(c.ioChannel, b)
}

// infoUser splits the user for the Client Info PDU. A Microsoft Entra ID
// account (AzureAD\user@domain) goes whole, with no domain, as if typed on
// the Windows login screen: given as domain AzureAD and user, Windows looks
// for a local account and refuses it.
func infoUser(user string) (u, domain string) {
	if EntraUser(user) {
		return user, ""
	}
	return splitUser(user)
}

// EntraUser tells whether a user name is a Microsoft Entra ID account
// written as Windows wants it on its login screen (AzureAD\user@domain).
func EntraUser(user string) bool {
	return strings.HasPrefix(strings.ToLower(user), `azuread\`)
}

// loginError makes a connection closed while logging in readable.
func loginError(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) || strings.Contains(err.Error(), "connection reset") {
		return errors.New("the RDP server closed the connection while logging in")
	}
	return err
}

// ---- Capabilities ----

func (c *Client) activate() error {
	for {
		ch, b, err := c.readMCS()
		if err != nil {
			return loginError(err)
		}
		if ch != c.ioChannel {
			c.channelData(ch, b)
			continue
		}
		if len(b) >= 6 && binary.LittleEndian.Uint16(b[2:])&0xf == 1 {
			return c.demandActive(b)
		}
		if err := c.slowPath(b); err != nil {
			return err
		}
	}
}

// demandActive reads the server's capabilities and answers with ours.
func (c *Client) demandActive(b []byte) error {
	if len(b) < 14 || binary.LittleEndian.Uint16(b[2:])&0xf != 1 {
		return errors.New("RDP: expected the server's capabilities")
	}
	c.shareID = binary.LittleEndian.Uint32(b[6:])
	srcLen := int(binary.LittleEndian.Uint16(b[10:]))
	p := b[14:]
	if srcLen+4 > len(p) {
		return errors.New("RDP: short capabilities")
	}
	p = p[srcLen:]
	n := int(binary.LittleEndian.Uint16(p))
	p = p[4:]
	w, h, bpp := c.cfg.Width, c.cfg.Height, 24
	for i := 0; i < n && len(p) >= 4; i++ {
		t := binary.LittleEndian.Uint16(p)
		l := int(binary.LittleEndian.Uint16(p[2:]))
		if l < 4 || l > len(p) {
			break
		}
		if t == 2 && l >= 16 { // bitmap
			bpp = int(binary.LittleEndian.Uint16(p[4:]))
			w = int(binary.LittleEndian.Uint16(p[12:]))
			h = int(binary.LittleEndian.Uint16(p[14:]))
		}
		p = p[l:]
	}
	c.bpp = bpp
	c.resize(w, h)
	if err := c.sendConfirmActive(w, h); err != nil {
		return err
	}
	// Finalisation: synchronise, cooperate, request control, fonts.
	for _, m := range []struct {
		t    byte
		data []byte
	}{
		{0x1f, append(le16(1), le16(1002)...)},
		{0x14, append(append(le16(4), le16(0)...), le32(0)...)},
		{0x14, append(append(le16(1), le16(0)...), le32(0)...)},
		{0x27, append(append(le16(0), le16(0)...), append(le16(3), le16(0x32)...)...)},
	} {
		if err := c.sendData(m.t, m.data); err != nil {
			return err
		}
	}
	return nil
}

func capSet(t int, body ...[]byte) []byte {
	b := bytes.Join(body, nil)
	return append(append(le16(t), le16(4+len(b))...), b...)
}

func (c *Client) sendConfirmActive(w, h int) error {
	ime := make([]byte, 64)
	caps := [][]byte{
		// General: fast-path output, no bitmap compression header, long
		// credentials, refresh rect and suppress output.
		capSet(1, le16(1), le16(3), le16(0x200), le16(0), le16(0), le16(0x0001|0x0004|0x0400), le16(0), le16(0), le16(0), []byte{1, 1}),
		// Bitmap.
		capSet(2, le16(c.bpp), le16(1), le16(1), le16(1), le16(w), le16(h), le16(0), le16(1), le16(1), []byte{0, 0}, le16(1), le16(0)),
		// Order: no drawing orders, everything comes as bitmaps.
		capSet(3, make([]byte, 16), le32(0), le16(1), le16(20), le16(0), le16(1), le16(0), le16(0x2a), make([]byte, 32), le16(0), le16(0), le32(0), le32(230400), le16(0), le16(0), le16(0), le16(0)),
		// Bitmap cache: none.
		capSet(4, make([]byte, 36)),
		// Pointer: colour pointers, a cache of 25.
		capSet(8, le16(1), le16(25), le16(25)),
		// Input: scan codes, fast-path, Unicode, horizontal wheel.
		capSet(13, le16(0x0001|0x0004|0x0008|0x0010|0x0020|0x0100), le16(0), le32(c.cfg.KeyboardLayout), le32(4), le32(0), le32(12), ime),
		capSet(15, le32(0)),
		capSet(16, make([]byte, 40), le32(0), le16(0), le16(0)),
		capSet(17, le32(0), le16(0), le16(0)),
		capSet(20, le32(0), le32(1600)),
		capSet(12, le16(0), le16(0)),
		capSet(5, le16(0), le16(0), le16(2), le16(2)), // control
		capSet(7, le16(0), le16(0), le16(0), le16(0)), // activation
		capSet(9, le16(0), le16(0)),                   // share
		capSet(14, le16(1), le16(0)),                  // font
		capSet(10, le16(6), le16(0)),                  // colour cache
		// Multifragment update: big bitmaps in one update.
		capSet(26, le32(8<<20)),
		// Large pointer: up to 96x96.
		capSet(27, le16(1)),
	}
	body := bytes.Join(caps, nil)
	src := []byte("YACM\x00")
	pdu := bytes.Join([][]byte{
		le32(c.shareID), le16(1002), le16(len(src)), le16(len(body) + 4), src,
		le16(len(caps)), le16(0), body,
	}, nil)
	return c.sendMCS(c.ioChannel, c.shareControl(0x13, pdu))
}

func (c *Client) shareControl(pduType int, body []byte) []byte {
	return append(append(append(le16(6+len(body)), le16(pduType)...), le16(int(c.userID))...), body...)
}

// sendData sends a data PDU of type t.
func (c *Client) sendData(t byte, data []byte) error {
	h := le32(c.shareID)
	h = append(h, 0, 1)
	h = append(h, le16(len(data))...)
	h = append(h, t, 0, 0, 0)
	return c.sendMCS(c.ioChannel, c.shareControl(0x17, append(h, data...)))
}

// ---- The screen ----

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
	same := w == c.width && h == c.height
	if !same {
		c.width, c.height = w, h
		c.fb = make([]byte, w*h*4)
		for i := 3; i < len(c.fb); i += 4 {
			c.fb[i] = 255
		}
	}
	c.mu.Unlock()
	if !same && c.OnResize != nil {
		c.OnResize(w, h)
	}
}

// Close ends the connection.
func (c *Client) Close() error { return c.conn.Close() }

// Run reads what the server sends until the connection ends.
func (c *Client) Run() error {
	for {
		first, err := c.r.ReadByte()
		if err != nil {
			return c.ended(err)
		}
		if first == 3 {
			b, err := c.readTPKT()
			if err != nil {
				return c.ended(err)
			}
			if len(b) < 3 || b[1] != 0xf0 {
				continue
			}
			ch, data, err := c.parseMCS(b[3:])
			if err != nil {
				return err
			}
			if data == nil {
				continue
			}
			if ch == c.ioChannel {
				if err := c.slowPath(data); err != nil {
					return err
				}
			} else {
				c.channelData(ch, data)
			}
			continue
		}
		if first&3 != 0 {
			return fmt.Errorf("RDP: unknown packet %#x", first)
		}
		n, err := c.r.ReadByte()
		if err != nil {
			return c.ended(err)
		}
		size := int(n)
		hdr := 2
		if n&0x80 != 0 {
			lo, err := c.r.ReadByte()
			if err != nil {
				return c.ended(err)
			}
			size = int(n&0x7f)<<8 | int(lo)
			hdr = 3
		}
		if size < hdr {
			return errors.New("RDP: bad fast-path length")
		}
		b := make([]byte, size-hdr)
		if _, err := io.ReadFull(c.r, b); err != nil {
			return c.ended(err)
		}
		if first&0xc0 != 0 {
			return errors.New("RDP: the server encrypts with the old RDP security, which YACM does not support")
		}
		if err := c.fastPath(b); err != nil {
			return err
		}
	}
}

func (c *Client) ended(err error) error {
	if c.errInfo != 0 {
		return errors.New(errInfoText(c.errInfo))
	}
	return err
}

// slowPath handles a share control PDU on the I/O channel.
func (c *Client) slowPath(b []byte) error {
	for len(b) >= 6 {
		total := int(binary.LittleEndian.Uint16(b))
		if total == 0x8000 { // flow control: skip
			total = 8
		}
		if total < 6 || total > len(b) {
			total = len(b)
		}
		pdu := b[:total]
		b = b[total:]
		switch binary.LittleEndian.Uint16(pdu[2:]) & 0xf {
		case 1:
			if err := c.demandActive(pdu); err != nil {
				return err
			}
		case 6: // deactivate all: a demand active follows
		case 7:
			if len(pdu) < 18 {
				continue
			}
			if err := c.dataPDU(pdu[14], pdu[18:]); err != nil {
				return err
			}
		case 0xa:
			return errors.New("the RDP server redirects to another server, which YACM does not follow yet")
		}
	}
	return nil
}

func (c *Client) dataPDU(t byte, d []byte) error {
	switch t {
	case 0x02: // update
		if len(d) >= 2 && binary.LittleEndian.Uint16(d) == 1 {
			return c.bitmapUpdate(d[2:])
		}
	case 0x1b: // pointer
		if len(d) >= 4 {
			c.pointer(slowPointer(binary.LittleEndian.Uint16(d)), d[4:])
		}
	case 0x2f: // error info
		if len(d) >= 4 {
			if v := binary.LittleEndian.Uint32(d); v != 0 {
				c.errInfo = v
			}
		}
	}
	return nil
}

// fastPath handles fast-path updates.
func (c *Client) fastPath(b []byte) error {
	for len(b) >= 3 {
		hdr := b[0]
		code := hdr & 0xf
		frag := (hdr >> 4) & 3
		i := 1
		if hdr>>6&2 != 0 {
			return errors.New("RDP: the server compresses updates, which YACM did not ask for")
		}
		size := int(binary.LittleEndian.Uint16(b[i:]))
		i += 2
		if i+size > len(b) {
			return errors.New("RDP: fast-path update longer than its packet")
		}
		data := b[i : i+size]
		b = b[i+size:]
		switch frag {
		case 2: // first
			c.frag = append(c.frag[:0], data...)
			continue
		case 3: // next
			c.frag = append(c.frag, data...)
			if len(c.frag) > 64<<20 {
				return errors.New("RDP: update too big")
			}
			continue
		case 1: // last
			data = append(c.frag, data...)
			c.frag = nil
		}
		switch code {
		case 1:
			if len(data) >= 2 {
				if err := c.bitmapUpdate(data[2:]); err != nil {
					return err
				}
			}
		case 5:
			c.pointer(ptrHidden, nil)
		case 6:
			c.pointer(ptrDefault, nil)
		case 9:
			c.pointer(ptrColor, data)
		case 0xa:
			c.pointer(ptrCached, data)
		case 0xb:
			c.pointer(ptrNew, data)
		case 0xc:
			c.pointer(ptrLarge, data)
		}
	}
	return nil
}

func errInfoText(v uint32) string {
	switch v {
	case 1:
		return "an administrator disconnected the session"
	case 2:
		return "an administrator logged the session off"
	case 3:
		return "the session was idle too long"
	case 4:
		return "the login took too long"
	case 5:
		return "another user connected to the session"
	case 6:
		return "the RDP server ran out of memory"
	case 7:
		return "the RDP server refused the connection"
	case 9:
		return "the user may not log in with Remote Desktop"
	case 0xa:
		return "the RDP server wants the password typed again"
	case 0xb:
		return "the session was disconnected"
	case 0xc:
		return "the session was logged off"
	}
	if v >= 0x100 && v <= 0x10a {
		return fmt.Sprintf("the RDP server's licensing failed (error %#x)", v)
	}
	return fmt.Sprintf("the RDP server ended the session (error %#x)", v)
}

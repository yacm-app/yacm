// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package rdp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"io"
	"net"
	"slices"
	"strings"
	"testing"
)

func TestRLE(t *testing.T) {
	const w = 4
	white, black := uint32(0xffffff), uint32(0)
	red, blue := uint32(0xff0000), uint32(0x0000ff)
	px := func(p uint32) []byte { return []byte{byte(p), byte(p >> 8), byte(p >> 16)} }
	cat := func(parts ...[]byte) []byte { return bytes.Join(parts, nil) }
	for _, tc := range []struct {
		name string
		h    int
		src  []byte
		want []uint32
	}{
		{"colour run", 1, cat([]byte{0x64}, px(red)), []uint32{red, red, red, red}},
		{"colour image", 1, cat([]byte{0x84}, px(red), px(blue), px(white), px(black)), []uint32{red, blue, white, black}},
		{"special white and black", 1, []byte{0xfd, 0xfe, 0xfd, 0xfe}, []uint32{white, black, white, black}},
		// The first line: a foreground run is white (the start colour).
		{"first line fg run", 1, []byte{0x24}, []uint32{white, white, white, white}},
		{"set fg run", 1, cat([]byte{0xc4}, px(blue)), []uint32{blue, blue, blue, blue}},
		{"dithered", 1, cat([]byte{0xe2}, px(red), px(blue)), []uint32{red, blue, red, blue}},
		// A background run on the first line is black; on the next line it
		// copies the line above.
		{"bg run", 2, cat([]byte{0x84}, px(red), px(blue), px(white), px(black), []byte{0x04}), []uint32{red, blue, white, black, red, blue, white, black}},
		// Two background runs in a row: the second starts with the
		// foreground colour XORed with the pixel above.
		{"bg bg", 2, cat([]byte{0x84}, px(red), px(blue), px(white), px(black), []byte{0x02, 0x02}), []uint32{red, blue, white, black, red, blue, white ^ white, black}},
		// Foreground/background image on the first line: bits set are
		// the foreground colour, clear ones black.
		{"fgbg first line", 1, cat([]byte{0xd0, 0x03}, px(red), []byte{0x05}), []uint32{red, black, red, black}},
		{"fgbg next line", 2, cat([]byte{0x64}, px(blue), []byte{0xd0, 0x03}, px(red), []byte{0x05}), []uint32{blue, blue, blue, blue, blue ^ red, blue, blue ^ red, blue}},
		{"mega colour run", 1, cat([]byte{0xf3, 4, 0}, px(red)), []uint32{red, red, red, red}},
		{"long run length", 10, cat([]byte{0x60, 8}, px(red)), slices.Repeat([]uint32{red}, 40)},
	} {
		got, err := decodeRLE(tc.src, w, tc.h, 24)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: %06x, want %06x", tc.name, got, tc.want)
		}
	}
	if _, err := decodeRLE([]byte{0x65, 0, 0, 0xff}, w, 1, 24); err == nil {
		t.Error("a run past the bitmap was taken")
	}
	if _, err := decodeRLE([]byte{0x84, 1}, w, 1, 24); err == nil {
		t.Error("short data was taken")
	}
	// 16 bits: RGB565.
	got, err := decodeRLE([]byte{0x64, 0x00, 0xf8}, w, 1, 16)
	if err != nil || got[0] != 0xf800 {
		t.Fatalf("16 bits: %x %v", got, err)
	}
	if r, g, b, _ := rgb(0xf800, 16); r != 255 || g != 0 || b != 0 {
		t.Fatal(r, g, b)
	}
}

// fakeConn records what the client writes.
type fakeConn struct {
	net.Conn
	out bytes.Buffer
}

func (f *fakeConn) Write(b []byte) (int, error) { return f.out.Write(b) }
func (f *fakeConn) Close() error                { return nil }

func testClient() (*Client, *fakeConn) {
	a, b := net.Pipe()
	_ = b
	f := &fakeConn{Conn: a}
	c := &Client{conn: f, r: bufio.NewReader(a), userID: 1007, ioChannel: 1003, clipChannel: 1004, chanBuf: map[uint16][]byte{}, pointers: map[uint16]*Cursor{}, clip: &clipboard{}}
	c.resize(16, 8)
	return c, f
}

func TestInputEvents(t *testing.T) {
	c, f := testClient()
	c.Key("KeyA", true)
	c.Key("ArrowUp", false)
	c.Pointer(5, 6, 1)
	c.Pointer(7, 8, 1)
	c.Pointer(7, 8, 0)
	c.Pointer(7, 8, 8)
	c.Sync(4)
	want := []byte{
		0x04, 4, 0x00, 0x1e, // A down
		0x04, 4, 0x03, 0x48, // up arrow released, extended
		0x04, 9, 0x20, 0x00, 0x90, 5, 0, 6, 0, // left down
		0x04, 9, 0x20, 0x00, 0x08, 7, 0, 8, 0, // move
		0x04, 9, 0x20, 0x00, 0x10, 7, 0, 8, 0, // left up
		0x04, 9, 0x20, 0x78, 0x02, 7, 0, 8, 0, // wheel up
		0x04, 3, 0x64, // sync: Caps Lock
	}
	if !bytes.Equal(f.out.Bytes(), want) {
		t.Fatalf("got  % x\nwant % x", f.out.Bytes(), want)
	}
	f.out.Reset()
	c.Type("é\n")
	if want := []byte{0x10, 12, 0x80, 0xe9, 0, 0x81, 0xe9, 0, 0, 0x1c, 1, 0x1c}; !bytes.Equal(f.out.Bytes(), want) {
		t.Fatalf("typed % x", f.out.Bytes())
	}
	if ok, _ := c.Key("NoSuchKey", true); ok {
		t.Fatal("an unknown key was sent")
	}
}

// mcsData wraps a channel message as the server sends it.
func chunk(msg []byte, flags uint32) []byte {
	return append(append(le32(uint32(len(msg))), le32(flags)...), msg...)
}

// sentChannel reads the channel messages the client sent.
func sentChannel(t *testing.T, b []byte) [][]byte {
	t.Helper()
	var out [][]byte
	for len(b) > 0 {
		n := int(binary.BigEndian.Uint16(b[2:]))
		p := b[4:n]
		b = b[n:]
		// X.224 (3), MCS send data request (6), length.
		p = p[3+6:]
		l := int(p[0])
		if p[0]&0x80 != 0 {
			l = int(binary.BigEndian.Uint16(p) & 0x7fff)
			p = p[2:]
		} else {
			p = p[1:]
		}
		out = append(out, p[8:l])
	}
	return out
}

func TestClipboard(t *testing.T) {
	c, f := testClient()
	var got string
	c.OnClipboard = func(s string) { got = s }
	caps := append(append(le16(1), le16(0)...), append(append(le16(1), le16(12)...), append(le32(2), le32(2)...)...)...)
	c.channelData(1004, chunk(clipPDU(cbClipCaps, 0, caps), 3))
	c.channelData(1004, chunk(clipPDU(cbMonitorReady, 0, nil), 3))
	sent := sentChannel(t, f.out.Bytes())
	if len(sent) != 2 || binary.LittleEndian.Uint16(sent[0]) != cbClipCaps || binary.LittleEndian.Uint16(sent[1]) != cbFormatList {
		t.Fatalf("sent %x", sent)
	}
	f.out.Reset()
	// The server has text: we ask for it and get it in two chunks.
	list := append(le32(cfUnicodeText), 0, 0)
	list = append(list, append(le32(cfText), 0, 0)...)
	c.channelData(1004, chunk(clipPDU(cbFormatList, 0, list), 3))
	sent = sentChannel(t, f.out.Bytes())
	if len(sent) != 2 || binary.LittleEndian.Uint16(sent[1]) != cbDataRequest || binary.LittleEndian.Uint32(sent[1][8:]) != cfUnicodeText {
		t.Fatalf("sent %x", sent)
	}
	resp := clipPDU(cbDataResponse, 1, append(utf16le("show run ✓"), 0, 0))
	c.channelData(1004, append(append(le32(uint32(len(resp))), le32(1)...), resp[:10]...))
	c.channelData(1004, append(append(le32(uint32(len(resp))), le32(2)...), resp[10:]...))
	if got != "show run ✓" {
		t.Fatalf("got %q", got)
	}
	// Ours: offered, then sent when the server asks.
	f.out.Reset()
	c.Clipboard("hello")
	c.channelData(1004, chunk(clipPDU(cbDataRequest, 0, le32(cfUnicodeText)), 3))
	sent = sentChannel(t, f.out.Bytes())
	if len(sent) != 2 || binary.LittleEndian.Uint16(sent[0]) != cbFormatList || fromUTF16(sent[1][8:]) != "hello" {
		t.Fatalf("sent %x", sent)
	}
}

func TestBitmapAndPointer(t *testing.T) {
	c, _ := testClient()
	var dirty []image.Rectangle
	c.OnUpdate = func(r []image.Rectangle) { dirty = r }
	// An uncompressed 4x2 bitmap at (2,1), 24 bits, bottom-up: the bottom
	// row red, the top row blue.
	row := func(p []byte) []byte { return bytes.Repeat(p, 4) }
	data := append(row([]byte{0, 0, 255}), row([]byte{255, 0, 0})...)
	upd := append(le16(1), le16(2)...)
	upd = append(upd, le16(1)...)
	upd = append(upd, le16(5)...)
	upd = append(upd, le16(2)...)
	upd = append(upd, le16(4)...)
	upd = append(upd, le16(2)...)
	upd = append(upd, le16(24)...)
	upd = append(upd, le16(0)...)
	upd = append(upd, le16(len(data))...)
	upd = append(upd, data...)
	if err := c.fastPath(append([]byte{0x01}, append(le16(len(upd)+2), append(le16(1), upd...)...)...)); err != nil {
		t.Fatal(err)
	}
	if len(dirty) != 1 || dirty[0] != image.Rect(2, 1, 6, 3) {
		t.Fatalf("dirty %v", dirty)
	}
	img := c.Picture(image.Rect(0, 0, 16, 8))
	if p := img.RGBAAt(3, 1); p.B != 255 || p.R != 0 {
		t.Fatalf("top %v", p)
	}
	if p := img.RGBAAt(3, 2); p.R != 255 || p.B != 0 {
		t.Fatalf("bottom %v", p)
	}

	// A 2x2 colour pointer: XOR red, AND mask making the right column
	// transparent.
	var cur *Cursor
	c.OnCursor = func(x *Cursor) { cur = x }
	xor := bytes.Repeat([]byte{0, 0, 255}, 4) // rows of 6 bytes (already even)
	and := []byte{0x40, 0, 0x40, 0}
	attr := append(le16(3), le16(1)...)
	attr = append(attr, le16(0)...)
	attr = append(attr, le16(2)...)
	attr = append(attr, le16(2)...)
	attr = append(attr, le16(len(and))...)
	attr = append(attr, le16(len(xor))...)
	attr = append(attr, xor...)
	attr = append(attr, and...)
	c.pointer(ptrColor, attr)
	if cur == nil || cur.HotX != 1 || cur.Image.Bounds().Dx() != 2 {
		t.Fatalf("cursor %+v", cur)
	}
	if p := cur.Image.RGBAAt(0, 0); p.R != 255 || p.A != 255 {
		t.Fatalf("left %v", p)
	}
	if p := cur.Image.RGBAAt(1, 0); p.A != 255 {
		t.Fatalf("right (inverted, shown black) %v", p)
	}
	cur = nil
	c.pointer(ptrCached, le16(3))
	if cur == nil || cur.HotX != 1 {
		t.Fatal("the cached pointer was not used")
	}
	c.pointer(ptrHidden, nil)
	if cur == nil || cur.Image != nil {
		t.Fatal("not hidden")
	}
}

// A Microsoft Entra ID account goes whole into the Client Info PDU, with no
// domain, as typed on the Windows login screen; other users are split.
func TestInfoUser(t *testing.T) {
	for _, c := range []struct{ in, user, domain string }{
		{`AzureAD\icavar@example.onmicrosoft.com`, `AzureAD\icavar@example.onmicrosoft.com`, ""},
		{`azuread\someone@example.com`, `azuread\someone@example.com`, ""},
		{`CORP\jsmith`, "jsmith", "CORP"},
		{`jsmith@corp.example`, "jsmith@corp.example", ""},
		{"jsmith", "jsmith", ""},
	} {
		if u, d := infoUser(c.in); u != c.user || d != c.domain {
			t.Errorf("%s: %q %q", c.in, u, d)
		}
	}
	if !EntraUser(`AzureAD\x@y`) || EntraUser(`CORP\x`) || EntraUser("x@y") {
		t.Error("EntraUser")
	}
}

// The login screen asks for TLS only; a server that wants NLA says so in
// words that point to the setting.
func TestLogonScreenNegotiation(t *testing.T) {
	cl, sv := net.Pipe()
	defer cl.Close()
	got := make(chan uint32, 1)
	go func() {
		defer sv.Close()
		b := make([]byte, 64)
		n, _ := io.ReadAtLeast(sv, b, 4)
		for n < int(binary.BigEndian.Uint16(b[2:])) {
			m, err := sv.Read(b[n:])
			if err != nil {
				return
			}
			n += m
		}
		got <- binary.LittleEndian.Uint32(b[n-4 : n])
		// Connection confirm with RDP_NEG_FAILURE, HYBRID_REQUIRED_BY_SERVER.
		x := []byte{14, 0xd0, 0, 0, 0, 0, 0, 3, 0, 8, 0, 5, 0, 0, 0}
		sv.Write(append([]byte{3, 0, 0, byte(4 + len(x))}, x...))
	}()
	_, err := Connect(context.Background(), cl, Config{LogonScreen: true, Credentials: func(context.Context, bool) (string, string, error) { return "", "", nil }})
	if want := <-got; want != protoSSL {
		t.Fatalf("requested protocols %d", want)
	}
	if err == nil || !strings.Contains(err.Error(), "set Sign-in to Automatic") {
		t.Fatalf("error %v", err)
	}
}

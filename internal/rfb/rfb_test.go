// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package rfb

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/aes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/md5"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"io"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"
)

// server is a small VNC server for the tests.
type server struct {
	t        *testing.T
	nc       net.Conn
	version  string // "003.008"
	sec      []byte // offered security types
	password string
	ardUser  string
	w, h     int
	gotUser  string // what the client sent with ARD
	gotPass  string
	ven      []uint32 // VeNCrypt subtypes offered
	cert     tls.Certificate
	venPick  uint32
	tight    []uint32 // Tight security type: logins offered (1 none, 2 VNC)
	tightSig []string // their vendor and signature, if not the standard ones
	tightGot uint32   // the login the client chose
}

func (s *server) send(v ...any) {
	for _, x := range v {
		if err := binary.Write(s.nc, binary.BigEndian, x); err != nil && !errors.Is(err, io.ErrClosedPipe) {
			s.t.Error(err)
		}
	}
}

func (s *server) recv(n int) []byte {
	b := make([]byte, n)
	if _, err := io.ReadFull(s.nc, b); err != nil && !errors.Is(err, io.ErrClosedPipe) && !errors.Is(err, io.EOF) {
		s.t.Error(err) // a closed pipe: the client gave up, as some tests want
	}
	return b
}

// login runs the handshake up to ServerInit; false if the login failed.
func (s *server) login() bool {
	s.nc.Write([]byte("RFB " + s.version + "\n"))
	got := string(s.recv(12))
	v38 := strings.HasPrefix(got, "RFB 003.008")
	v33 := strings.HasPrefix(got, "RFB 003.003")
	var pick byte
	if v33 {
		pick = s.sec[0]
		s.send(uint32(pick))
	} else {
		s.send(uint8(len(s.sec)))
		s.nc.Write(s.sec)
		pick = s.recv(1)[0]
	}
	ok := true
	switch pick {
	case secVNC:
		challenge := []byte("0123456789abcdef")
		s.nc.Write(challenge)
		resp := s.recv(16)
		want, _ := vncResponse(s.password, challenge)
		ok = bytes.Equal(resp, want)
	case secARD:
		ok = s.ard()
	case secVeN:
		ok = s.veNCrypt()
	case secTight:
		ok = s.tightAuth()
	}
	if (pick != secNone && !(pick == secTight && len(s.tight) == 0)) || v38 {
		if ok {
			s.send(uint32(0))
		} else {
			s.send(uint32(1))
			if v38 {
				msg := "Authentication failed"
				s.send(uint32(len(msg)))
				s.nc.Write([]byte(msg))
			}
			return false
		}
	}
	s.recv(1) // shared
	name := "test desktop"
	s.send(uint16(s.w), uint16(s.h), [16]byte{}, uint32(len(name)))
	s.nc.Write([]byte(name))
	if pick == secTight {
		// Interaction capabilities: 1 server message, 0 client, 2 encodings.
		s.send(uint16(1), uint16(0), uint16(2), uint16(0))
		for _, c := range []string{"TGHTFTS_LSDATA", "TGHTCOPYRECT_", "TGHTTIGHT___"} {
			s.send(uint32(1))
			s.nc.Write([]byte(fmt.Sprintf("%-12.12s", c)))
		}
	}
	return true
}

// tightAuth is the server side of TightVNC's security type: one tunnel
// (none), then the logins in s.tight.
func (s *server) tightAuth() bool {
	s.send(uint32(1), uint32(0))
	s.nc.Write([]byte("TGHTNOTUNNEL"))
	if t := binary.BigEndian.Uint32(s.recv(4)); t != 0 {
		s.t.Errorf("tunnel %d", t)
	}
	s.send(uint32(len(s.tight)))
	for i, l := range s.tight {
		s.send(l)
		sig := map[uint32]string{1: "STDVNOAUTH__", 2: "STDVVNCAUTH_"}[l]
		if i < len(s.tightSig) {
			sig = s.tightSig[i]
		}
		s.nc.Write([]byte(sig))
	}
	if len(s.tight) == 0 {
		return true
	}
	s.tightGot = binary.BigEndian.Uint32(s.recv(4))
	if s.tightGot == 1 {
		return true
	}
	challenge := []byte("0123456789abcdef")
	s.nc.Write(challenge)
	want, _ := vncResponse(s.password, challenge)
	return bytes.Equal(s.recv(16), want)
}

// veNCrypt is the server side of VeNCrypt.
func (s *server) veNCrypt() bool {
	s.nc.Write([]byte{0, 2})
	if v := s.recv(2); v[1] != 2 {
		s.t.Errorf("VeNCrypt version %v", v)
	}
	s.nc.Write([]byte{0})
	s.send(uint8(len(s.ven)))
	for _, v := range s.ven {
		s.send(v)
	}
	var pick uint32
	if err := binary.Read(s.nc, binary.BigEndian, &pick); err != nil {
		return false
	}
	s.venPick = pick
	s.nc.Write([]byte{1})
	tc := tls.Server(s.nc, &tls.Config{Certificates: []tls.Certificate{s.cert}})
	if err := tc.Handshake(); err != nil {
		return false
	}
	s.nc = tc
	switch pick {
	case venX509Vnc:
		challenge := []byte("0123456789abcdef")
		s.nc.Write(challenge)
		want, _ := vncResponse(s.password, challenge)
		return bytes.Equal(s.recv(16), want)
	case venX509Plain:
		var ul, pl uint32
		binary.Read(s.nc, binary.BigEndian, &ul)
		binary.Read(s.nc, binary.BigEndian, &pl)
		s.gotUser, s.gotPass = string(s.recv(int(ul))), string(s.recv(int(pl)))
		return s.gotUser == s.ardUser && s.gotPass == s.password
	}
	return true
}

func testCert(t *testing.T) tls.Certificate {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "vnc"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

func TestVeNCrypt(t *testing.T) {
	cert := testCert(t)
	var seen *x509.Certificate
	trust := func(c *x509.Certificate) error { seen = c; return nil }
	// User and password inside TLS, chosen over the plain VNC password.
	s := &server{version: "003.008", sec: []byte{secVNC, secVeN}, ven: []uint32{venTLSVnc, venX509Vnc, venX509Plain}, cert: cert, password: "pw", ardUser: "root@pam", w: 8, h: 4}
	c, err := pipe(t, s, Config{Certificate: trust, Credentials: func(_ context.Context, needUser bool) (string, string, error) {
		if !needUser {
			t.Error("no user asked")
		}
		return "root@pam", "pw", nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !c.TLS || c.Auth != "TLS, user and password" || s.venPick != venX509Plain || seen == nil || seen.Subject.CommonName != "vnc" {
		t.Fatalf("auth %q tls %v pick %d", c.Auth, c.TLS, s.venPick)
	}
	// VNC password inside TLS.
	s = &server{version: "003.008", sec: []byte{secVeN}, ven: []uint32{venX509Vnc}, cert: cert, password: "pw", w: 8, h: 4}
	if c, err = pipe(t, s, Config{Certificate: trust, Credentials: pass("pw")}); err != nil || c.Auth != "TLS, VNC password" {
		t.Fatalf("x509vnc: %v", err)
	}
	// A refused certificate stops the login.
	s = &server{version: "003.008", sec: []byte{secVeN}, ven: []uint32{venX509None}, cert: cert, w: 8, h: 4}
	if _, err = pipe(t, s, Config{Certificate: func(*x509.Certificate) error { return errors.New("not trusted") }}); err == nil || !strings.Contains(err.Error(), "not trusted") {
		t.Fatalf("refused certificate: %v", err)
	}
	// Only anonymous TLS: ErrAnonTLS, so the caller tries again without.
	s = &server{version: "003.008", sec: []byte{secVNC, secVeN}, ven: []uint32{venTLSVnc}, cert: cert, w: 8, h: 4}
	if _, err = pipe(t, s, Config{Certificate: trust, Credentials: pass("pw")}); !errors.Is(err, ErrAnonTLS) {
		t.Fatalf("anonymous TLS: %v", err)
	}
	// Without a certificate check VeNCrypt is not chosen.
	s = &server{version: "003.008", sec: []byte{secVeN, secVNC}, password: "pw", w: 8, h: 4}
	if c, err = pipe(t, s, Config{Credentials: pass("pw"), NoVeNCrypt: true}); err != nil || c.TLS || c.Auth != "VNC password" {
		t.Fatalf("no VeNCrypt: %v", err)
	}
}

// ard is the server side of Apple Remote Desktop's login.
func (s *server) ard() bool {
	p, _ := new(big.Int).SetString("FFFFFFFFFFFFFFFFC90FDAA22168C234C4C6628B80DC1CD129024E088A67CC74020BBEA63B139B22514A08798E3404DDEF9519B3CD3A431B302B0A6DF25F14374FE1356D6D51C245E485B576625E7EC6F44C42E9A637ED6B0BFF5CB6F406B7EDEE386BFB5A899FA5AE9F24117C4B1FE649286651ECE65381FFFFFFFFFFFFFFFF", 16)
	keyLen := 128
	priv := big.NewInt(123456789)
	pub := new(big.Int).Exp(big.NewInt(2), priv, p)
	s.send(uint16(2), uint16(keyLen))
	s.nc.Write(p.FillBytes(make([]byte, keyLen)))
	s.nc.Write(pub.FillBytes(make([]byte, keyLen)))
	enc := s.recv(128)
	cpub := new(big.Int).SetBytes(s.recv(keyLen))
	secret := new(big.Int).Exp(cpub, priv, p)
	key := md5.Sum(secret.FillBytes(make([]byte, keyLen)))
	blk, _ := aes.NewCipher(key[:])
	plain := make([]byte, 128)
	for i := 0; i < 128; i += 16 {
		blk.Decrypt(plain[i:i+16], enc[i:i+16])
	}
	cstr := func(b []byte) string { return string(b[:bytes.IndexByte(b, 0)]) }
	s.gotUser, s.gotPass = cstr(plain[:64]), cstr(plain[64:])
	return s.gotUser == s.ardUser && s.gotPass == s.password
}

// readSetup reads SetPixelFormat, SetEncodings and the first request. A
// client that gave up right after the login (it refused the certificate,
// say) closed the connection instead: there is nothing to check then, and
// the test looks at the client's error.
func (s *server) readSetup() {
	pf := make([]byte, 20)
	if _, err := io.ReadFull(s.nc, pf); err != nil {
		return
	}
	if pf[0] != 0 || pf[4] != 32 || pf[7] != 1 {
		s.t.Errorf("pixel format %v", pf)
	}
	hdr := make([]byte, 4)
	if _, err := io.ReadFull(s.nc, hdr); err != nil {
		return
	}
	if hdr[0] != 2 {
		s.t.Errorf("set encodings: %v", hdr)
	}
	s.recv(4 * int(binary.BigEndian.Uint16(hdr[2:])))
	s.recv(10) // update request
}

func pipe(t *testing.T, s *server, cfg Config) (*Client, error) {
	t.Helper()
	a, b := net.Pipe()
	s.nc = b
	s.t = t
	done := make(chan bool, 1)
	go func() { done <- s.login() }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	type res struct {
		c   *Client
		err error
	}
	ch := make(chan res, 1)
	go func() { c, err := Connect(ctx, a, cfg); ch <- res{c, err} }()
	var r res
	select {
	case ok := <-done:
		if ok {
			s.readSetup()
		}
		r = <-ch
	case r = <-ch:
		// The client gave up first: unblock the server.
		a.Close()
		<-done
	}
	t.Cleanup(func() { a.Close(); b.Close() })
	return r.c, r.err
}

func pass(p string) Credentials {
	return func(context.Context, bool) (string, string, error) { return "", p, nil }
}

func TestVNCPasswordLogin(t *testing.T) {
	s := &server{version: "003.008", sec: []byte{18, secVNC}, password: "secret", w: 64, h: 32}
	c, err := pipe(t, s, Config{Credentials: pass("secret")})
	if err != nil {
		t.Fatal(err)
	}
	if c.Name != "test desktop" || c.Version != "3.8" || c.Auth != "VNC password" {
		t.Fatalf("got %q %q %q", c.Name, c.Version, c.Auth)
	}
	if w, h := c.Size(); w != 64 || h != 32 {
		t.Fatalf("size %dx%d", w, h)
	}
}

func TestVNCWrongPassword(t *testing.T) {
	s := &server{version: "003.008", sec: []byte{secVNC}, password: "secret", w: 8, h: 8}
	_, err := pipe(t, s, Config{Credentials: pass("nope")})
	if !errors.Is(err, ErrAuth) || !strings.Contains(err.Error(), "Authentication failed") {
		t.Fatalf("got %v", err)
	}
}

func TestVNC33NoPassword(t *testing.T) {
	s := &server{version: "003.003", sec: []byte{secNone}, w: 8, h: 8}
	c, err := pipe(t, s, Config{})
	if err != nil {
		t.Fatal(err)
	}
	if c.Version != "3.3" || c.Auth != "no password" {
		t.Fatalf("got %q %q", c.Version, c.Auth)
	}
}

func TestAppleVersionAndARD(t *testing.T) {
	s := &server{version: "003.889", sec: []byte{secARD}, ardUser: "jsmith", password: "pw", w: 8, h: 8}
	c, err := pipe(t, s, Config{Credentials: func(_ context.Context, needUser bool) (string, string, error) {
		if !needUser {
			t.Error("ARD should ask for a user")
		}
		return "jsmith", "pw", nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if c.Version != "3.8" || c.Auth != "Apple Remote Desktop" {
		t.Fatalf("got %q %q", c.Version, c.Auth)
	}
}

// TightVNC with a password offers only its own security type, with the
// VNC password inside; its ServerInit has capabilities after the name.
func TestTightSecurity(t *testing.T) {
	s := &server{version: "003.008", sec: []byte{secTight}, tight: []uint32{1, 2}, password: "secret", w: 64, h: 32}
	c, err := pipe(t, s, Config{Credentials: pass("secret")})
	if err != nil {
		t.Fatal(err)
	}
	if c.Auth != "Tight, VNC password" || s.tightGot != 2 || c.Name != "test desktop" {
		t.Fatalf("got %q, login %d, name %q", c.Auth, s.tightGot, c.Name)
	}
	if w, h := c.Size(); w != 64 || h != 32 {
		t.Fatalf("size %dx%d", w, h)
	}
	s = &server{version: "003.008", sec: []byte{secTight}, tight: []uint32{2}, password: "secret", w: 8, h: 8}
	if _, err := pipe(t, s, Config{Credentials: pass("nope")}); !errors.Is(err, ErrAuth) {
		t.Fatalf("wrong password: %v", err)
	}
	// A VNC password under a code of its own is known by its signature.
	s = &server{version: "003.008", sec: []byte{secTight}, tight: []uint32{1133}, tightSig: []string{"TGHTVNCAUTH_"}, password: "secret", w: 8, h: 8}
	if c, err = pipe(t, s, Config{Credentials: pass("secret")}); err != nil || s.tightGot != 1133 || c.Auth != "Tight, VNC password" {
		t.Fatalf("own code: %v, login %d", err, s.tightGot)
	}
	// An unknown login is shown with its signature.
	s = &server{version: "003.008", sec: []byte{secTight}, tight: []uint32{1133}, tightSig: []string{"XYZWSOMEAUTH"}, w: 8, h: 8}
	if _, err = pipe(t, s, Config{}); err == nil || !strings.Contains(err.Error(), `1133 "XYZWSOMEAUTH"`) {
		t.Fatalf("unknown login: %v", err)
	}
	// TightVNC 4's own password login.
	s = &server{version: "003.008", sec: []byte{secTight}, tight: []uint32{1133}, tightSig: []string{"TGHTSRP6DUAL"}, w: 8, h: 8}
	if _, err = pipe(t, s, Config{}); err == nil || !strings.Contains(err.Error(), "TightVNC 4 (SRP-6a)") {
		t.Fatalf("TightVNC 4: %v", err)
	}
	for _, v := range []string{"003.008", "003.007"} {
		s = &server{version: v, sec: []byte{secTight}, w: 8, h: 8}
		c, err = pipe(t, s, Config{})
		if err != nil || c.Auth != "Tight, no password" {
			t.Fatalf("%s no password: %v %q", v, err, c.Auth)
		}
	}
}

// UltraVNC's own logins are named, with what to change on the server.
func TestUltraVNCSecurity(t *testing.T) {
	for _, c := range []struct {
		offered []byte
		want    string
	}{
		{[]byte{17, 117, 115, 114}, "UltraVNC, UltraVNC extras, UltraVNC encryption plugin, UltraVNC encryption plugin): UltraVNC's encryption plugin (SecureVNC) is on"},
		{[]byte{17, 113}, "turn off Require MS Logon"},
	} {
		a, b := net.Pipe()
		go func() {
			b.Write([]byte("RFB 003.008\n"))
			io.ReadFull(b, make([]byte, 12))
			b.Write(append([]byte{byte(len(c.offered))}, c.offered...))
			b.Close()
		}()
		_, err := Connect(context.Background(), a, Config{})
		a.Close()
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%v: %v", c.offered, err)
		}
	}
}

func TestUnknownSecurity(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	go func() {
		b.Write([]byte("RFB 003.008\n"))
		io.ReadFull(b, make([]byte, 12))
		b.Write([]byte{2, 18, 19})
		b.Close()
	}()
	_, err := Connect(context.Background(), a, Config{})
	if err == nil || !strings.Contains(err.Error(), "TLS, VeNCrypt") {
		t.Fatalf("got %v", err)
	}
}

func TestNotVNC(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	go func() { b.Write([]byte("SSH-2.0-Open")); b.Close() }()
	_, err := Connect(context.Background(), a, Config{})
	if err == nil || !strings.Contains(err.Error(), "not a VNC server") {
		t.Fatalf("got %v", err)
	}
}

// rect writes a rectangle header.
func (s *server) rect(x, y, w, h int, enc int32) {
	s.send(uint16(x), uint16(y), uint16(w), uint16(h), enc)
}

var (
	red   = [4]byte{255, 0, 0, 255}
	green = [4]byte{0, 255, 0, 255}
	blue  = [4]byte{0, 0, 255, 255}
	white = [4]byte{255, 255, 255, 255}
)

func px(c [4]byte) []byte  { return []byte{c[0], c[1], c[2], 0} }
func cpx(c [4]byte) []byte { return c[:3] }

func at(img *image.RGBA, x, y int) [4]byte {
	i := img.PixOffset(x, y)
	return [4]byte(img.Pix[i : i+4])
}

func TestUpdates(t *testing.T) {
	s := &server{version: "003.008", sec: []byte{secNone}, w: 100, h: 80}
	c, err := pipe(t, s, Config{})
	if err != nil {
		t.Fatal(err)
	}
	updates := make(chan []image.Rectangle, 4)
	c.OnUpdate = func(r []image.Rectangle) { updates <- r }
	cut := make(chan string, 1)
	c.OnCutText = func(s string) { cut <- s }
	bell := make(chan bool, 1)
	c.OnBell = func() { bell <- true }
	resized := make(chan image.Point, 1)
	c.OnResize = func(w, h int) { resized <- image.Pt(w, h) }
	runErr := make(chan error, 1)
	go func() { runErr <- c.Run() }()

	var zbuf bytes.Buffer
	zw := zlib.NewWriter(&zbuf)
	zrle := func(tiles ...[]byte) {
		zbuf.Reset()
		for _, t := range tiles {
			zw.Write(t)
		}
		zw.Flush()
		s.send(uint32(zbuf.Len()))
		s.nc.Write(zbuf.Bytes())
	}

	s.send(uint8(0), uint8(0), uint16(6))
	// Raw 2x2 at (0,0): red, green / blue, white.
	s.rect(0, 0, 2, 2, encRaw)
	s.nc.Write(bytes.Join([][]byte{px(red), px(green), px(blue), px(white)}, nil))
	// CopyRect: the 2x2 to (10,10).
	s.rect(10, 10, 2, 2, encCopyRect)
	s.send(uint16(0), uint16(0))
	// Hextile 20x20 at (20,0): background blue, a green 3x2 subrect at (1,1).
	s.rect(20, 0, 20, 20, encHextile)
	s.nc.Write([]byte{2 | 4 | 8})
	s.nc.Write(px(blue))
	s.nc.Write(px(green))
	s.nc.Write([]byte{1, 0x11, 0x21}) // one subrect: x1 y1, w3 h2
	// The second tile (4x16, x 36..40): raw red.
	s.nc.Write([]byte{1})
	for i := 0; i < 4*16; i++ {
		s.nc.Write(px(red))
	}
	// The tiles below (rows 16..20): background only (same as before).
	s.nc.Write([]byte{0, 0})
	// ZRLE 70x10 at (0,40): a solid tile and a 6x10 packed-palette tile.
	s.rect(0, 40, 70, 10, encZRLE)
	packed := []byte{2}
	packed = append(packed, cpx(red)...)
	packed = append(packed, cpx(white)...)
	for y := 0; y < 10; y++ {
		packed = append(packed, 0b01010100) // red white red white red white
	}
	zrle(append([]byte{1}, cpx(green)...), packed)
	// ZRLE again (same stream): plain runs and palette runs, 64x2 each.
	s.rect(0, 60, 64, 2, encZRLE)
	runs := []byte{128}
	runs = append(runs, cpx(blue)...)
	runs = append(runs, 99) // 100 blue
	runs = append(runs, cpx(red)...)
	runs = append(runs, 27) // 28 red
	zrle(runs)
	s.rect(0, 70, 64, 2, encZRLE)
	pr := []byte{130}
	pr = append(pr, cpx(white)...)
	pr = append(pr, cpx(green)...)
	pr = append(pr, 0|128, 99) // 100 white
	pr = append(pr, 1|128, 26) // 27 green
	pr = append(pr, 0)         // 1 white
	zrle(pr)

	select {
	case r := <-updates:
		if len(r) != 6 {
			t.Fatalf("rects %v", r)
		}
	case err := <-runErr:
		t.Fatal(err)
	case <-time.After(5 * time.Second):
		t.Fatal("no update")
	}
	s.recv(10) // the next request
	img := c.Picture(image.Rect(0, 0, 100, 80))
	checks := []struct {
		x, y int
		want [4]byte
	}{
		{0, 0, red}, {1, 0, green}, {0, 1, blue}, {1, 1, white},
		{10, 10, red}, {11, 11, white},
		{20, 0, blue}, {21, 1, green}, {23, 2, green}, {24, 1, blue}, {21, 3, blue},
		{37, 5, red}, {25, 18, blue},
		{0, 40, green}, {63, 49, green}, {64, 40, red}, {65, 40, white}, {69, 49, white},
		{0, 60, blue}, {35, 61, blue}, {36, 61, red}, {63, 61, red},
		{0, 70, white}, {35, 71, white}, {36, 71, green}, {62, 71, green}, {63, 71, white},
		{50, 30, [4]byte{0, 0, 0, 255}},
	}
	for _, ch := range checks {
		if got := at(img, ch.x, ch.y); got != ch.want {
			t.Errorf("(%d,%d) = %v, want %v", ch.x, ch.y, got, ch.want)
		}
	}

	// A new size, the clipboard and the bell.
	s.send(uint8(0), uint8(0), uint16(1))
	s.rect(0, 0, 50, 40, encDesktopSize)
	select {
	case p := <-resized:
		if p != image.Pt(50, 40) {
			t.Fatalf("resized to %v", p)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no resize")
	}
	<-updates
	req := s.recv(10)
	if binary.BigEndian.Uint16(req[6:]) != 50 || req[1] != 1 {
		t.Fatalf("request %v", req)
	}
	s.send(uint8(3), [3]byte{}, uint32(5))
	s.nc.Write([]byte("caf\xe9!"))
	if got := <-cut; got != "café!" {
		t.Fatalf("cut text %q", got)
	}
	s.send(uint8(2))
	<-bell

	// What the client sends.
	go func() {
		c.Pointer(5, 6, 1)
		c.Key(0xff0d, true)
		c.CutText("hi ✓")
	}()
	if got := s.recv(6); !bytes.Equal(got, []byte{5, 1, 0, 5, 0, 6}) {
		t.Fatalf("pointer %v", got)
	}
	if got := s.recv(8); !bytes.Equal(got, []byte{4, 1, 0, 0, 0, 0, 0xff, 0x0d}) {
		t.Fatalf("key %v", got)
	}
	if got := s.recv(12); !bytes.Equal(got, []byte{6, 0, 0, 0, 0, 0, 0, 4, 'h', 'i', ' ', '?'}) {
		t.Fatalf("cut text %v", got)
	}

	s.nc.Close()
	if err := <-runErr; err == nil {
		t.Fatal("Run did not end")
	}
}

func TestBadRectangle(t *testing.T) {
	s := &server{version: "003.008", sec: []byte{secNone}, w: 10, h: 10}
	c, err := pipe(t, s, Config{})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		s.send(uint8(0), uint8(0), uint16(1))
		s.rect(5, 5, 10, 10, encRaw)
	}()
	if err := c.Run(); err == nil || !strings.Contains(err.Error(), "outside the screen") {
		t.Fatalf("got %v", err)
	}
}

func TestVNCKey(t *testing.T) {
	// Each byte of "password" with its bits reversed.
	if k := vncKey("password"); !bytes.Equal(k, []byte{0x0e, 0x86, 0xce, 0xce, 0xee, 0xf6, 0x4e, 0x26}) {
		t.Fatalf("key %x", k)
	}
}

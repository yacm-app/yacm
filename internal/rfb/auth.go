// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package rfb

import (
	"bufio"
	"context"
	"crypto/aes"
	"crypto/des"
	"crypto/md5"
	"crypto/rand"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"math/big"
	"math/bits"
)

// vncKey makes the DES key of a VNC password: its first eight characters,
// each byte with its bits in reverse order (as the first VNC viewer did).
func vncKey(password string) []byte {
	key := make([]byte, 8)
	copy(key, password)
	for i, b := range key {
		key[i] = bits.Reverse8(b)
	}
	return key
}

// vncResponse encrypts the 16-byte challenge with the password.
func vncResponse(password string, challenge []byte) ([]byte, error) {
	if len(challenge) != 16 {
		return nil, errors.New("the VNC challenge is not 16 bytes")
	}
	// VNC authentication is DES by its definition (RFC 6143 section 7.2.2):
	// a server that asks for it can be answered no other way. The session
	// says that VNC itself is not encrypted.
	blk, err := des.NewCipher(vncKey(password))
	if err != nil {
		return nil, err
	}
	out := make([]byte, 16)
	blk.Encrypt(out[:8], challenge[:8])
	blk.Encrypt(out[8:], challenge[8:])
	return out, nil
}

func (c *Client) vncAuth(ctx context.Context, cfg Config) error {
	challenge, err := c.readBytes(16)
	if err != nil {
		return err
	}
	_, pass, err := c.credentials(ctx, cfg, false)
	if err != nil {
		return err
	}
	resp, err := vncResponse(pass, challenge)
	if err != nil {
		return err
	}
	return c.write(resp)
}

// ardAuth is Apple Remote Desktop's login (macOS Screen Sharing): a
// Diffie-Hellman exchange, then the user name and password encrypted with
// AES-128 and the MD5 of the shared secret as the key.
func (c *Client) ardAuth(ctx context.Context, cfg Config) error {
	var hdr struct{ Gen, KeyLen uint16 }
	if err := c.read(&hdr); err != nil {
		return err
	}
	if hdr.KeyLen < 16 || hdr.KeyLen > 1024 {
		return fmt.Errorf("the Apple Remote Desktop key is %d bytes", hdr.KeyLen)
	}
	pb, err := c.readBytes(int(hdr.KeyLen))
	if err != nil {
		return err
	}
	sb, err := c.readBytes(int(hdr.KeyLen))
	if err != nil {
		return err
	}
	user, pass, err := c.credentials(ctx, cfg, true)
	if err != nil {
		return err
	}
	resp, pub, err := ardResponse(int(hdr.Gen), pb, sb, user, pass)
	if err != nil {
		return err
	}
	return c.write(append(resp, pub...))
}

// ardResponse returns the encrypted credentials and our public key.
func ardResponse(gen int, primeB, serverPubB []byte, user, pass string) ([]byte, []byte, error) {
	keyLen := len(primeB)
	p := new(big.Int).SetBytes(primeB)
	g := big.NewInt(int64(gen))
	serverPub := new(big.Int).SetBytes(serverPubB)
	one := big.NewInt(1)
	if p.Cmp(big.NewInt(3)) < 0 || serverPub.Cmp(one) <= 0 || serverPub.Cmp(new(big.Int).Sub(p, one)) >= 0 {
		return nil, nil, errors.New("the Apple Remote Desktop key is not valid")
	}
	priv, err := rand.Int(rand.Reader, p)
	if err != nil {
		return nil, nil, err
	}
	pub := new(big.Int).Exp(g, priv, p)
	secret := new(big.Int).Exp(serverPub, priv, p)
	sum := md5.Sum(secret.FillBytes(make([]byte, keyLen))) // the protocol's key derivation

	creds := make([]byte, 128)
	if _, err := rand.Read(creds); err != nil {
		return nil, nil, err
	}
	put := func(dst []byte, s string) error {
		if len(s) > 63 {
			return errors.New("the user name or password is longer than 63 bytes")
		}
		copy(dst, s)
		dst[len(s)] = 0
		return nil
	}
	if err := put(creds[:64], user); err != nil {
		return nil, nil, err
	}
	if err := put(creds[64:], pass); err != nil {
		return nil, nil, err
	}
	blk, err := aes.NewCipher(sum[:])
	if err != nil {
		return nil, nil, err
	}
	out := make([]byte, 128)
	for i := 0; i < 128; i += 16 { // ECB, as the protocol defines it
		blk.Encrypt(out[i:i+16], creds[i:i+16])
	}
	return out, pub.FillBytes(make([]byte, keyLen)), nil
}

// veNCrypt is VeNCrypt (security type 19): the server's list of subtypes,
// then TLS with the server's certificate, then the login inside it.
func (c *Client) veNCrypt(ctx context.Context, cfg Config) error {
	v, err := c.readBytes(2)
	if err != nil {
		return err
	}
	if v[0] != 0 || v[1] < 2 {
		return fmt.Errorf("VeNCrypt %d.%d is not supported", v[0], v[1])
	}
	if err := c.write([]byte{0, 2}); err != nil {
		return err
	}
	ack, err := c.readBytes(1)
	if err != nil {
		return err
	}
	if ack[0] != 0 {
		return errors.New("the VNC server refused VeNCrypt 0.2")
	}
	n, err := c.readBytes(1)
	if err != nil {
		return err
	}
	if n[0] == 0 {
		return errors.New("the VNC server offers no VeNCrypt login")
	}
	raw, err := c.readBytes(int(n[0]) * 4)
	if err != nil {
		return err
	}
	offered := map[uint32]bool{}
	for i := 0; i < len(raw); i += 4 {
		offered[binary.BigEndian.Uint32(raw[i:])] = true
	}
	var pick uint32
	for _, want := range []uint32{venX509Plain, venX509Vnc, venX509None} {
		if offered[want] && pick == 0 {
			pick = want
		}
	}
	if pick == 0 {
		// Choose something the server accepts, then hang up: the caller
		// connects again without VeNCrypt.
		if offered[venTLSNone] || offered[venTLSVnc] || offered[venTLSPlain] {
			return ErrAnonTLS
		}
		return errors.New("the VNC server offers VeNCrypt only without encryption")
	}
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], pick)
	if err := c.write(b[:]); err != nil {
		return err
	}
	ok, err := c.readBytes(1)
	if err != nil {
		return err
	}
	if ok[0] != 1 {
		return errors.New("the VNC server refused the TLS login it offered")
	}
	// VNC servers use their own certificates: the caller trusts one on first
	// use, below, like RDP (VeNCrypt is only chosen with that check).
	trustOnFirstUse := cfg.Certificate != nil
	tc := tls.Client(c.nc, &tls.Config{
		InsecureSkipVerify: trustOnFirstUse,
		MinVersion:         tls.VersionTLS12,
	})
	if err := tc.HandshakeContext(ctx); err != nil {
		return fmt.Errorf("TLS with the VNC server: %w", err)
	}
	// Nothing is sent before the certificate is trusted. A refused one closes
	// the connection under TLS: a close_notify would wait for a server that
	// is already writing.
	cs := tc.ConnectionState()
	if len(cs.PeerCertificates) == 0 {
		c.nc.Close()
		return errors.New("the VNC server sent no certificate")
	}
	if trustOnFirstUse {
		if err := cfg.Certificate(cs.PeerCertificates[0]); err != nil {
			c.nc.Close()
			return err
		}
	}
	c.nc, c.r, c.TLS = tc, bufio.NewReaderSize(tc, 64<<10), true
	switch pick {
	case venX509None:
		c.Auth = "TLS, no password"
	case venX509Vnc:
		c.Auth = "TLS, VNC password"
		return c.vncAuth(ctx, cfg)
	case venX509Plain:
		c.Auth = "TLS, user and password"
		user, pass, err := c.credentials(ctx, cfg, true)
		if err != nil {
			return err
		}
		msg := make([]byte, 8, 8+len(user)+len(pass))
		binary.BigEndian.PutUint32(msg[0:], uint32(len(user)))
		binary.BigEndian.PutUint32(msg[4:], uint32(len(pass)))
		msg = append(append(msg, user...), pass...)
		return c.write(msg)
	}
	return nil
}

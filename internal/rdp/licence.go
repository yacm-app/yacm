// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package rdp

// Licensing [MS-RDPELE]: servers that are Remote Desktop Session Hosts
// (and xrdp) ask the client for a licence. YACM answers like a client
// without one; the server then gives it a temporary licence or lets it in.
// MD5, SHA-1, RC4 and raw RSA are what the protocol defines.

import (
	"crypto/md5"
	"crypto/rand"
	"crypto/rc4"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"math/big"
)

const (
	licRequest           = 0x01
	licPlatformChallenge = 0x02
	licNewLicence        = 0x03
	licUpgradeLicence    = 0x04
	licNewRequest        = 0x13
	licChallengeResponse = 0x15
	licErrorAlert        = 0xff
)

type licensing struct {
	clientRandom, serverRandom []byte
	macKey, encKey             []byte
}

func saltedHash(salt, in, r1, r2 []byte) []byte {
	sh := sha1.New()
	sh.Write(in)
	sh.Write(salt)
	sh.Write(r1)
	sh.Write(r2)
	h := md5.New()
	h.Write(salt)
	h.Write(sh.Sum(nil))
	return h.Sum(nil)
}

// keys derives the MAC salt key and the licensing encryption key.
func (l *licensing) keys(premaster []byte) {
	var master []byte
	for _, s := range []string{"A", "BB", "CCC"} {
		master = append(master, saltedHash(premaster, []byte(s), l.clientRandom, l.serverRandom)...)
	}
	var blob []byte
	for _, s := range []string{"A", "BB", "CCC"} {
		blob = append(blob, saltedHash(master, []byte(s), l.serverRandom, l.clientRandom)...)
	}
	l.macKey = blob[:16]
	h := md5.New()
	h.Write(blob[16:32])
	h.Write(l.clientRandom)
	h.Write(l.serverRandom)
	l.encKey = h.Sum(nil)
}

func (l *licensing) mac(data []byte) []byte {
	sh := sha1.New()
	sh.Write(l.macKey)
	for i := 0; i < 40; i++ {
		sh.Write([]byte{0x36})
	}
	sh.Write(le32(uint32(len(data))))
	sh.Write(data)
	h := md5.New()
	h.Write(l.macKey)
	for i := 0; i < 48; i++ {
		h.Write([]byte{0x5c})
	}
	h.Write(sh.Sum(nil))
	return h.Sum(nil)
}

func (l *licensing) rc4(b []byte) []byte {
	c, _ := rc4.NewCipher(l.encKey)
	out := make([]byte, len(b))
	c.XORKeyStream(out, b)
	return out
}

func blob(t int, data []byte) []byte {
	return append(append(le16(t), le16(len(data))...), data...)
}

func readBlob(b []byte) (data, rest []byte, err error) {
	if len(b) < 4 {
		return nil, nil, errors.New("licence: short blob")
	}
	n := int(binary.LittleEndian.Uint16(b[2:]))
	if 4+n > len(b) {
		return nil, nil, errors.New("licence: blob out of the message")
	}
	return b[4 : 4+n], b[4+n:], nil
}

// serverKey reads the server certificate of the licence request: a
// proprietary RSA key or an X.509 chain. Empty: the TLS key.
func serverKey(cert []byte, tlsCert *x509.Certificate) (*rsa.PublicKey, error) {
	if len(cert) < 4 {
		if k, ok := tlsCert.PublicKey.(*rsa.PublicKey); ok {
			return k, nil
		}
		return nil, errors.New("licence: the server has no RSA key")
	}
	switch binary.LittleEndian.Uint32(cert) & 0x7fffffff {
	case 1:
		// dwSigAlgId, dwKeyAlgId, then the RSA key blob.
		if len(cert) < 16 {
			return nil, errors.New("licence: short certificate")
		}
		k, _, err := readBlob(cert[12:])
		if err != nil {
			return nil, err
		}
		if len(k) < 20 || string(k[:4]) != "RSA1" {
			return nil, errors.New("licence: not an RSA key")
		}
		keyLen := int(binary.LittleEndian.Uint32(k[4:]))
		exp := int(binary.LittleEndian.Uint32(k[16:]))
		if 20+keyLen > len(k) || keyLen < 16 {
			return nil, errors.New("licence: short RSA key")
		}
		mod := make([]byte, keyLen-8)
		for i := range mod { // little-endian
			mod[i] = k[20+len(mod)-1-i]
		}
		return &rsa.PublicKey{N: new(big.Int).SetBytes(mod), E: exp}, nil
	case 2:
		if len(cert) < 8 {
			return nil, errors.New("licence: short certificate chain")
		}
		n := int(binary.LittleEndian.Uint32(cert[4:]))
		p := cert[8:]
		var last []byte
		for i := 0; i < n && len(p) >= 4; i++ {
			l := int(binary.LittleEndian.Uint32(p))
			if 4+l > len(p) {
				return nil, errors.New("licence: certificate out of the chain")
			}
			last = p[4 : 4+l]
			p = p[4+l:]
		}
		c, err := x509.ParseCertificate(last)
		if err != nil {
			return nil, fmt.Errorf("licence: %w", err)
		}
		if k, ok := c.PublicKey.(*rsa.PublicKey); ok {
			return k, nil
		}
		return nil, errors.New("licence: the certificate has no RSA key")
	}
	return nil, errors.New("licence: unknown certificate version")
}

// rawRSA encrypts with the public key, numbers little-endian, as the
// licensing protocol does (no padding: the input is random).
func rawRSA(k *rsa.PublicKey, in []byte) []byte {
	le := make([]byte, len(in))
	for i := range in {
		le[i] = in[len(in)-1-i]
	}
	c := new(big.Int).Exp(new(big.Int).SetBytes(le), big.NewInt(int64(k.E)), k.N)
	n := (k.N.BitLen() + 7) / 8
	be := c.FillBytes(make([]byte, n))
	out := make([]byte, n+8)
	for i := range be {
		out[i] = be[n-1-i]
	}
	return out
}

func (c *Client) sendLicence(t byte, body []byte) error {
	b := append(le16(0x0080), le16(0)...)
	b = append(b, t, 0x83)
	b = append(b, le16(4+len(body))...)
	return c.sendMCS(c.ioChannel, append(b, body...))
}

// licence runs the licensing exchange (after the client info).
func (c *Client) licence(tlsCert *x509.Certificate, user string) error {
	var l *licensing
	for {
		ch, b, err := c.readMCS()
		if err != nil {
			return loginError(err)
		}
		if b == nil {
			continue
		}
		if ch != c.ioChannel {
			c.channelData(ch, b)
			continue
		}
		if len(b) < 8 {
			return errors.New("RDP: short licence message")
		}
		if binary.LittleEndian.Uint16(b[2:]) == 0x0011 {
			// No licence messages: this is already the capabilities.
			return c.demandActive(b)
		}
		msg := b[8:]
		switch b[4] {
		case licErrorAlert:
			if len(msg) >= 4 && binary.LittleEndian.Uint32(msg) == 7 { // STATUS_VALID_CLIENT
				return nil
			}
			code := uint32(0)
			if len(msg) >= 4 {
				code = binary.LittleEndian.Uint32(msg)
			}
			return fmt.Errorf("the RDP server's licensing failed (code %d): it may have no licences left", code)
		case licRequest:
			if l, err = c.newLicenceRequest(msg, tlsCert, user); err != nil {
				return err
			}
		case licPlatformChallenge:
			if l == nil {
				return errors.New("licence: a challenge before the request")
			}
			if err := c.challengeResponse(l, msg); err != nil {
				return err
			}
		case licNewLicence, licUpgradeLicence:
			return nil // YACM keeps no licences: the server issues a new one next time
		default:
			return fmt.Errorf("RDP: licence message %#x", b[4])
		}
	}
}

func (c *Client) newLicenceRequest(msg []byte, tlsCert *x509.Certificate, user string) (*licensing, error) {
	if len(msg) < 32+12 {
		return nil, errors.New("licence: short request")
	}
	l := &licensing{serverRandom: append([]byte{}, msg[:32]...)}
	p := msg[32:]
	// Product info: version, company name, product id.
	p = p[4:]
	for i := 0; i < 2; i++ {
		if len(p) < 4 {
			return nil, errors.New("licence: short product info")
		}
		n := int(binary.LittleEndian.Uint32(p))
		if 4+n > len(p) {
			return nil, errors.New("licence: product info out of the message")
		}
		p = p[4+n:]
	}
	_, p, err := readBlob(p) // key exchange list
	if err != nil {
		return nil, err
	}
	cert, _, err := readBlob(p)
	if err != nil {
		return nil, err
	}
	key, err := serverKey(cert, tlsCert)
	if err != nil {
		return nil, err
	}
	l.clientRandom = make([]byte, 32)
	premaster := make([]byte, 48)
	if _, err := rand.Read(l.clientRandom); err != nil {
		return nil, err
	}
	if _, err := rand.Read(premaster); err != nil {
		return nil, err
	}
	l.keys(premaster)
	u, _ := splitUser(user)
	if u == "" {
		u = "yacm"
	}
	name := c.cfg.ClientName
	if name == "" {
		name = "YACM"
	}
	body := append(le32(1), le32(0x04010000)...) // RSA; Windows NT, Microsoft
	body = append(body, l.clientRandom...)
	body = append(body, blob(0x0002, rawRSA(key, premaster))...)
	body = append(body, blob(0x000f, append([]byte(u), 0))...)
	body = append(body, blob(0x0010, append([]byte(name), 0))...)
	return l, c.sendLicence(licNewRequest, body)
}

func (c *Client) challengeResponse(l *licensing, msg []byte) error {
	if len(msg) < 4 {
		return errors.New("licence: short challenge")
	}
	enc, _, err := readBlob(msg[4:])
	if err != nil {
		return err
	}
	challenge := l.rc4(enc)
	resp := append(append(le16(0x0100), le16(0xff00)...), le16(3)...)
	resp = append(resp, le16(len(challenge))...)
	resp = append(resp, challenge...)
	hwid := le32(0x04010000)
	id := make([]byte, 16)
	copy(id, "YACM-"+c.cfg.ClientName)
	hwid = append(hwid, id...)
	body := blob(0x0009, l.rc4(resp))
	body = append(body, blob(0x0009, l.rc4(hwid))...)
	body = append(body, l.mac(append(append([]byte{}, resp...), hwid...))...)
	return c.sendLicence(licChallengeResponse, body)
}

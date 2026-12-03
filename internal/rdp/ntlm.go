// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package rdp

// NTLMv2 (MS-NLMP), as CredSSP uses it for Network Level Authentication.
// MD4, MD5 and RC4 are what the protocol defines; there is no other way
// to speak it.

import (
	"bytes"
	"crypto/hmac"
	"crypto/md5"
	"crypto/rand"
	"crypto/rc4"
	"encoding/binary"
	"errors"
	"strings"
	"time"
	"unicode/utf16"

	"golang.org/x/crypto/md4"
)

const (
	ntlmUnicode        = 0x00000001
	ntlmRequestTarget  = 0x00000004
	ntlmSign           = 0x00000010
	ntlmSeal           = 0x00000020
	ntlmNTLM           = 0x00000200
	ntlmAlwaysSign     = 0x00008000
	ntlmExtendedSecure = 0x00080000
	ntlmTargetInfo     = 0x00800000
	ntlmVersion        = 0x02000000
	ntlm128            = 0x20000000
	ntlmKeyExch        = 0x40000000
	ntlm56             = 0x80000000

	ntlmFlags = ntlm56 | ntlmKeyExch | ntlm128 | ntlmVersion | ntlmExtendedSecure | ntlmAlwaysSign | ntlmNTLM | ntlmSeal | ntlmSign | ntlmRequestTarget | ntlmUnicode
)

var ntlmSig = []byte("NTLMSSP\x00")

// version: Windows 10, NTLM revision 15.
var ntlmVer = []byte{10, 0, 0x61, 0x4a, 0, 0, 0, 15}

func utf16le(s string) []byte {
	u := utf16.Encode([]rune(s))
	b := make([]byte, 2*len(u))
	for i, c := range u {
		binary.LittleEndian.PutUint16(b[2*i:], c)
	}
	return b
}

func fromUTF16(b []byte) string {
	u := make([]uint16, len(b)/2)
	for i := range u {
		u[i] = binary.LittleEndian.Uint16(b[2*i:])
	}
	for len(u) > 0 && u[len(u)-1] == 0 {
		u = u[:len(u)-1]
	}
	return string(utf16.Decode(u))
}

func hmacMD5(key []byte, data ...[]byte) []byte {
	h := hmac.New(md5.New, key)
	for _, d := range data {
		h.Write(d)
	}
	return h.Sum(nil)
}

func md5Of(data ...[]byte) []byte {
	h := md5.New()
	for _, d := range data {
		h.Write(d)
	}
	return h.Sum(nil)
}

// ntowfv2 is the NTLMv2 hash of the password.
func ntowfv2(user, password, domain string) []byte {
	h := md4.New()
	h.Write(utf16le(password))
	return hmacMD5(h.Sum(nil), utf16le(strings.ToUpper(user)+domain))
}

type ntlm struct {
	user, password, domain, workstation string

	negotiate, challenge []byte
	flags                uint32

	// For tests; random or now when empty.
	clientChallenge []byte
	exportedKey     []byte
	stamp           []byte

	sendSign, recvSign []byte
	sendSeal, recvSeal *rc4.Cipher
	sendSeq, recvSeq   uint32
}

// splitUser takes DOMAIN\user apart; user@domain stays whole (a UPN).
func splitUser(s string) (user, domain string) {
	if i := strings.IndexByte(s, '\\'); i >= 0 {
		return s[i+1:], s[:i]
	}
	return s, ""
}

func (n *ntlm) negotiateMsg() []byte {
	b := make([]byte, 0, 40)
	b = append(b, ntlmSig...)
	b = binary.LittleEndian.AppendUint32(b, 1)
	b = binary.LittleEndian.AppendUint32(b, ntlmFlags)
	b = append(b, make([]byte, 16)...) // domain and workstation: none
	b = append(b, ntlmVer...)
	n.negotiate = b
	return b
}

// field reads a (length, max length, offset) field of an NTLM message.
func field(msg []byte, at int) ([]byte, error) {
	if at+8 > len(msg) {
		return nil, errors.New("NTLM: short message")
	}
	l := int(binary.LittleEndian.Uint16(msg[at:]))
	off := int(binary.LittleEndian.Uint32(msg[at+4:]))
	if l == 0 {
		return nil, nil
	}
	if off < 0 || off+l > len(msg) {
		return nil, errors.New("NTLM: field out of the message")
	}
	return msg[off : off+l], nil
}

// authenticateMsg answers the server's challenge.
func (n *ntlm) authenticateMsg(challenge []byte) ([]byte, error) {
	if len(challenge) < 48 || !bytes.Equal(challenge[:8], ntlmSig) || binary.LittleEndian.Uint32(challenge[8:]) != 2 {
		return nil, errors.New("NTLM: not a challenge message")
	}
	n.challenge = challenge
	n.flags = binary.LittleEndian.Uint32(challenge[20:]) & ntlmFlags
	serverChallenge := challenge[24:32]
	info, err := field(challenge, 40)
	if err != nil {
		return nil, err
	}

	// The target information, with the MIC flag added; a timestamp from
	// the server is used as ours.
	var pairs []byte
	var stamp []byte
	for p := info; len(p) >= 4; {
		id := binary.LittleEndian.Uint16(p)
		l := int(binary.LittleEndian.Uint16(p[2:]))
		if 4+l > len(p) {
			return nil, errors.New("NTLM: bad target information")
		}
		if id == 0 {
			break
		}
		if id == 7 && l == 8 {
			stamp = p[4:12]
		}
		if id != 6 {
			pairs = append(pairs, p[:4+l]...)
		}
		p = p[4+l:]
	}
	withMIC := stamp != nil
	if withMIC {
		pairs = append(pairs, 6, 0, 4, 0, 2, 0, 0, 0) // MsvAvFlags: a MIC is there
	}
	pairs = append(pairs, 0, 0, 0, 0)
	if stamp == nil {
		stamp = n.stamp
	}
	if stamp == nil {
		ft := uint64(time.Now().UnixNano()/100) + 116444736000000000 // FILETIME
		stamp = binary.LittleEndian.AppendUint64(nil, ft)
	}
	cc := n.clientChallenge
	if cc == nil {
		cc = make([]byte, 8)
		if _, err := rand.Read(cc); err != nil {
			return nil, err
		}
	}

	key := ntowfv2(n.user, n.password, n.domain)
	temp := []byte{1, 1, 0, 0, 0, 0, 0, 0}
	temp = append(temp, stamp...)
	temp = append(temp, cc...)
	temp = append(temp, 0, 0, 0, 0)
	temp = append(temp, pairs...)
	temp = append(temp, 0, 0, 0, 0)
	proof := hmacMD5(key, serverChallenge, temp)
	ntResp := append(append([]byte{}, proof...), temp...)
	lmResp := make([]byte, 24)
	if !withMIC {
		lmResp = append(hmacMD5(key, serverChallenge, cc), cc...)
	}
	baseKey := hmacMD5(key, proof)

	exported := baseKey
	var encKey []byte
	if n.flags&ntlmKeyExch != 0 {
		exported = n.exportedKey
		if exported == nil {
			exported = make([]byte, 16)
			if _, err := rand.Read(exported); err != nil {
				return nil, err
			}
		}
		c, _ := rc4.NewCipher(baseKey)
		encKey = make([]byte, 16)
		c.XORKeyStream(encKey, exported)
	}

	domain, user, ws := utf16le(n.domain), utf16le(n.user), utf16le(n.workstation)
	const head = 88
	msg := make([]byte, head)
	copy(msg, ntlmSig)
	binary.LittleEndian.PutUint32(msg[8:], 3)
	payload := []byte{}
	put := func(at int, data []byte) {
		binary.LittleEndian.PutUint16(msg[at:], uint16(len(data)))
		binary.LittleEndian.PutUint16(msg[at+2:], uint16(len(data)))
		binary.LittleEndian.PutUint32(msg[at+4:], uint32(head+len(payload)))
		payload = append(payload, data...)
	}
	put(12, lmResp)
	put(20, ntResp)
	put(28, domain)
	put(36, user)
	put(44, ws)
	put(52, encKey)
	binary.LittleEndian.PutUint32(msg[60:], n.flags)
	copy(msg[64:], ntlmVer)
	msg = append(msg, payload...)
	if withMIC {
		copy(msg[72:88], hmacMD5(exported, n.negotiate, n.challenge, msg))
	}

	n.sendSign = md5Of(exported, []byte("session key to client-to-server signing key magic constant\x00"))
	n.recvSign = md5Of(exported, []byte("session key to server-to-client signing key magic constant\x00"))
	n.sendSeal, _ = rc4.NewCipher(md5Of(exported, []byte("session key to client-to-server sealing key magic constant\x00")))
	n.recvSeal, _ = rc4.NewCipher(md5Of(exported, []byte("session key to server-to-client sealing key magic constant\x00")))
	return msg, nil
}

// seal encrypts a message and puts the 16-byte signature in front.
func (n *ntlm) seal(msg []byte) []byte {
	if len(msg) > 1<<20 {
		msg = msg[:1<<20] // CredSSP messages are small; nothing real is this long
	}
	seq := binary.LittleEndian.AppendUint32(nil, n.sendSeq)
	n.sendSeq++
	out := make([]byte, 16+len(msg))
	n.sendSeal.XORKeyStream(out[16:], msg)
	sum := hmacMD5(n.sendSign, seq, msg)[:8]
	binary.LittleEndian.PutUint32(out, 1)
	n.sendSeal.XORKeyStream(out[4:12], sum)
	copy(out[12:], seq)
	return out
}

// unseal checks and decrypts a message of the server.
func (n *ntlm) unseal(b []byte) ([]byte, error) {
	if len(b) < 16 {
		return nil, errors.New("NTLM: short sealed message")
	}
	msg := make([]byte, len(b)-16)
	n.recvSeal.XORKeyStream(msg, b[16:])
	sum := make([]byte, 8)
	n.recvSeal.XORKeyStream(sum, b[4:12])
	seq := binary.LittleEndian.AppendUint32(nil, n.recvSeq)
	n.recvSeq++
	if !hmac.Equal(sum, hmacMD5(n.recvSign, seq, msg)[:8]) || !bytes.Equal(b[12:16], seq) {
		return nil, errors.New("NTLM: the server's message does not check out")
	}
	return msg, nil
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package rdp

import (
	"bytes"
	"crypto/rc4"
	"encoding/binary"
	"encoding/hex"
	"testing"
)

func unhex(s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		panic(err)
	}
	return b
}

// challengeMsg builds a CHALLENGE_MESSAGE as the server would.
func challengeMsg(flags uint32, serverChallenge, info []byte) []byte {
	m := make([]byte, 56)
	copy(m, ntlmSig)
	binary.LittleEndian.PutUint32(m[8:], 2)
	binary.LittleEndian.PutUint32(m[20:], flags)
	copy(m[24:], serverChallenge)
	binary.LittleEndian.PutUint16(m[40:], uint16(len(info)))
	binary.LittleEndian.PutUint16(m[42:], uint16(len(info)))
	binary.LittleEndian.PutUint32(m[44:], 56)
	return append(m, info...)
}

func avPair(id uint16, v []byte) []byte {
	b := binary.LittleEndian.AppendUint16(nil, id)
	b = binary.LittleEndian.AppendUint16(b, uint16(len(v)))
	return append(b, v...)
}

// The NTLMv2 example of MS-NLMP section 4.2.4.
func TestNTLMv2Example(t *testing.T) {
	if got := ntowfv2("User", "Password", "Domain"); !bytes.Equal(got, unhex("0c868a403bfd7a93a3001ef22ef02e3f")) {
		t.Fatalf("NTOWFv2 %x", got)
	}
	info := append(avPair(2, utf16le("Domain")), avPair(1, utf16le("Server"))...)
	info = append(info, 0, 0, 0, 0)
	n := &ntlm{user: "User", password: "Password", domain: "Domain", workstation: "COMPUTER",
		clientChallenge: bytes.Repeat([]byte{0xaa}, 8), exportedKey: bytes.Repeat([]byte{0x55}, 16), stamp: make([]byte, 8)}
	n.negotiateMsg()
	msg, err := n.authenticateMsg(challengeMsg(0xe28a8233, unhex("0123456789abcdef"), info))
	if err != nil {
		t.Fatal(err)
	}
	lm, _ := field(msg, 12)
	nt, _ := field(msg, 20)
	enc, _ := field(msg, 52)
	if !bytes.Equal(lm, unhex("86c35097ac9cec102554764a57cccc19aaaaaaaaaaaaaaaa")) {
		t.Errorf("LMv2 %x", lm)
	}
	if !bytes.Equal(nt[:16], unhex("68cd0ab851e51c96aabc927bebef6a1c")) {
		t.Errorf("NTProofStr %x", nt[:16])
	}
	if !bytes.Equal(enc, unhex("c5dad2544fc9799094ce1ce90bc9d03e")) {
		t.Errorf("encrypted session key %x", enc)
	}
	sealed := n.seal(utf16le("Plaintext"))
	if !bytes.Equal(sealed[16:], unhex("54e50165bf1936dc996020c1811b0f06fb5f")) {
		t.Errorf("sealed %x", sealed[16:])
	}
	if !bytes.Equal(sealed[:16], unhex("010000007fb38ec5c55d497600000000")) {
		t.Errorf("signature %x", sealed[:16])
	}
}

// Sealing works both ways: a server with the same keys reads us.
func TestNTLMSealRoundTrip(t *testing.T) {
	info := append(avPair(7, make([]byte, 8)), 0, 0, 0, 0)
	key := bytes.Repeat([]byte{7}, 16)
	c := &ntlm{user: "jsmith", password: "pw", exportedKey: key}
	c.negotiateMsg()
	if _, err := c.authenticateMsg(challengeMsg(ntlmFlags, make([]byte, 8), info)); err != nil {
		t.Fatal(err)
	}
	// A "server": the same keys with the directions swapped.
	s := &ntlm{sendSign: c.recvSign, recvSign: c.sendSign}
	s.recvSeal, _ = rc4.NewCipher(md5Of(key, []byte("session key to client-to-server sealing key magic constant\x00")))
	for i := 0; i < 3; i++ {
		x := []byte{byte(i), 1, 2, 3}
		got, err := s.unseal(c.seal(x))
		if err != nil || !bytes.Equal(got, x) {
			t.Fatalf("round %d: %x %v", i, got, err)
		}
	}
	if user, dom := splitUser(`LAB\jsmith`); user != "jsmith" || dom != "LAB" {
		t.Fatal(user, dom)
	}
}

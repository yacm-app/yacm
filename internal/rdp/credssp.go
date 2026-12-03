// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package rdp

// CredSSP [MS-CSSP]: Network Level Authentication. The client proves who
// it is with NTLMv2 inside TLS, binds that to the server's TLS key, then
// hands over the password.

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"errors"
	"fmt"
	"io"
)

type negoToken struct {
	Token []byte `asn1:"explicit,tag:0"`
}

type tsRequest struct {
	Version     int         `asn1:"explicit,tag:0"`
	NegoTokens  []negoToken `asn1:"explicit,optional,tag:1"`
	AuthInfo    []byte      `asn1:"explicit,optional,tag:2"`
	PubKeyAuth  []byte      `asn1:"explicit,optional,tag:3"`
	ErrorCode   int64       `asn1:"explicit,optional,tag:4"`
	ClientNonce []byte      `asn1:"explicit,optional,tag:5"`
}

type tsPasswordCreds struct {
	Domain   []byte `asn1:"explicit,tag:0"`
	User     []byte `asn1:"explicit,tag:1"`
	Password []byte `asn1:"explicit,tag:2"`
}

type tsCredentials struct {
	Type        int    `asn1:"explicit,tag:0"`
	Credentials []byte `asn1:"explicit,tag:1"`
}

const credSSPVersion = 6

// readDER reads one DER value (a TSRequest) from the stream.
func readDER(r io.Reader) ([]byte, error) {
	h := make([]byte, 2)
	if _, err := io.ReadFull(r, h); err != nil {
		return nil, err
	}
	if h[0] != 0x30 {
		return nil, errors.New("CredSSP: not a TSRequest")
	}
	n := int(h[1])
	if h[1]&0x80 != 0 {
		k := int(h[1] & 0x7f)
		if k < 1 || k > 3 {
			return nil, errors.New("CredSSP: bad length")
		}
		lb := make([]byte, k)
		if _, err := io.ReadFull(r, lb); err != nil {
			return nil, err
		}
		h = append(h, lb...)
		n = 0
		for _, x := range lb {
			n = n<<8 | int(x)
		}
	}
	if n > 1<<20 {
		return nil, errors.New("CredSSP: message too long")
	}
	body := make([]byte, n)
	if _, err := io.ReadFull(r, body); err != nil {
		return nil, err
	}
	return append(h, body...), nil
}

func (c *Client) sendTS(req tsRequest) error {
	b, err := asn1.Marshal(req)
	if err != nil {
		return err
	}
	return c.write(b)
}

func (c *Client) readTS() (tsRequest, error) {
	var req tsRequest
	b, err := readDER(c.r)
	if err != nil {
		return req, err
	}
	if _, err := asn1.Unmarshal(b, &req); err != nil {
		return req, fmt.Errorf("CredSSP: %w", err)
	}
	if req.ErrorCode != 0 {
		return req, ntStatus(uint32(req.ErrorCode))
	}
	return req, nil
}

// ntStatus makes an NTSTATUS from the server readable.
func ntStatus(v uint32) error {
	switch v {
	case 0xc000006d:
		return fmt.Errorf("%w: wrong user name or password", ErrAuth)
	case 0xc000006e:
		return fmt.Errorf("%w: the account may not log in now", ErrAuth)
	case 0xc000006f:
		return fmt.Errorf("%w: the account may not log in at this time", ErrAuth)
	case 0xc0000071:
		return fmt.Errorf("%w: the password has expired", ErrAuth)
	case 0xc0000072:
		return fmt.Errorf("%w: the account is disabled", ErrAuth)
	case 0xc0000193:
		return fmt.Errorf("%w: the account has expired", ErrAuth)
	case 0xc0000224:
		return fmt.Errorf("%w: the password must be changed first", ErrAuth)
	case 0xc0000234:
		return fmt.Errorf("%w: the account is locked out", ErrAuth)
	case 0xc000015b:
		return fmt.Errorf("%w: the user may not log in with Remote Desktop", ErrAuth)
	}
	return fmt.Errorf("%w (error %#x)", ErrAuth, v)
}

// subjectPublicKey is the server's public key as CredSSP binds to it.
func subjectPublicKey(cert *x509.Certificate) ([]byte, error) {
	var spki struct {
		Algorithm pkix.AlgorithmIdentifier
		PublicKey asn1.BitString
	}
	if _, err := asn1.Unmarshal(cert.RawSubjectPublicKeyInfo, &spki); err != nil {
		return nil, err
	}
	return spki.PublicKey.Bytes, nil
}

func (c *Client) credSSP(ctx context.Context, cert *x509.Certificate, user, pass string) error {
	if user == "" {
		return fmt.Errorf("%w: Network Level Authentication needs a user name", ErrAuth)
	}
	pub, err := subjectPublicKey(cert)
	if err != nil {
		return fmt.Errorf("CredSSP: the server's key: %w", err)
	}
	u, domain := splitUser(user)
	n := &ntlm{user: u, password: pass, domain: domain, workstation: ""}
	if err := c.sendTS(tsRequest{Version: credSSPVersion, NegoTokens: []negoToken{{n.negotiateMsg()}}}); err != nil {
		return err
	}
	resp, err := c.readTS()
	if err != nil {
		return loginError(err)
	}
	if len(resp.NegoTokens) == 0 {
		return errors.New("CredSSP: no NTLM challenge from the server")
	}
	version := min(resp.Version, credSSPVersion)
	auth, err := n.authenticateMsg(resp.NegoTokens[0].Token)
	if err != nil {
		return err
	}
	req := tsRequest{Version: credSSPVersion, NegoTokens: []negoToken{{auth}}}
	var nonce []byte
	if version >= 5 {
		nonce = make([]byte, 32)
		if _, err := rand.Read(nonce); err != nil {
			return err
		}
		h := sha256.Sum256(bytes.Join([][]byte{[]byte("CredSSP Client-To-Server Binding Hash\x00"), nonce, pub}, nil))
		req.PubKeyAuth = n.seal(h[:])
		req.ClientNonce = nonce
	} else {
		req.PubKeyAuth = n.seal(pub)
	}
	if err := c.sendTS(req); err != nil {
		return err
	}
	resp, err = c.readTS()
	if err != nil {
		if errors.Is(err, ErrAuth) {
			return err
		}
		return fmt.Errorf("%w (the server closed the connection)", ErrAuth)
	}
	got, err := n.unseal(resp.PubKeyAuth)
	if err != nil {
		return err
	}
	var want []byte
	if version >= 5 {
		h := sha256.Sum256(bytes.Join([][]byte{[]byte("CredSSP Server-To-Client Binding Hash\x00"), nonce, pub}, nil))
		want = h[:]
	} else {
		want = append([]byte{}, pub...)
		want[0]++
	}
	if !bytes.Equal(got, want) {
		return errors.New("CredSSP: the server's answer is not bound to its TLS key (someone may be in between)")
	}
	creds, err := asn1.Marshal(tsPasswordCreds{Domain: utf16le(domain), User: utf16le(u), Password: utf16le(pass)})
	if err != nil {
		return err
	}
	ts, err := asn1.Marshal(tsCredentials{Type: 1, Credentials: creds})
	if err != nil {
		return err
	}
	_ = ctx
	return c.sendTS(tsRequest{Version: credSSPVersion, AuthInfo: n.seal(ts)})
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package rdp

// The clipboard channel [MS-RDPECLIP], text only (CF_UNICODETEXT).

import (
	"encoding/binary"
	"sync"
)

const (
	cbMonitorReady   = 1
	cbFormatList     = 2
	cbFormatListResp = 3
	cbDataRequest    = 4
	cbDataResponse   = 5
	cbClipCaps       = 7

	cfText        = 1
	cfUnicodeText = 13

	chanFirst = 0x1
	chanLast  = 0x2
)

type clipboard struct {
	mu        sync.Mutex
	longNames bool
	text      string // ours, offered to the server
	offered   bool
	asked     uint32 // the format we asked the server for
}

// channelData takes a virtual channel chunk; whole messages go on.
func (c *Client) channelData(ch uint16, b []byte) {
	if ch != c.clipChannel || c.clip == nil || len(b) < 8 {
		return
	}
	flags := binary.LittleEndian.Uint32(b[4:])
	if flags&chanFirst != 0 {
		c.chanBuf[ch] = nil
	}
	c.chanBuf[ch] = append(c.chanBuf[ch], b[8:]...)
	if len(c.chanBuf[ch]) > 16<<20 {
		c.chanBuf[ch] = nil
		return
	}
	if flags&chanLast == 0 {
		return
	}
	msg := c.chanBuf[ch]
	c.chanBuf[ch] = nil
	c.clipMessage(msg)
}

// sendChannel sends a message in chunks of 1600 bytes.
func (c *Client) sendChannel(ch uint16, msg []byte) error {
	for i := 0; i == 0 || i < len(msg); i += 1600 {
		end := min(i+1600, len(msg))
		flags := uint32(0x10) // show protocol
		if i == 0 {
			flags |= chanFirst
		}
		if end == len(msg) {
			flags |= chanLast
		}
		h := le32(uint32(len(msg)))
		h = append(h, le32(flags)...)
		if err := c.sendMCS(ch, append(h, msg[i:end]...)); err != nil {
			return err
		}
	}
	return nil
}

func clipPDU(t, flags int, data []byte) []byte {
	b := append(le16(t), le16(flags)...)
	b = append(b, le32(uint32(len(data)))...)
	return append(b, data...)
}

func (c *Client) clipSend(t, flags int, data []byte) {
	_ = c.sendChannel(c.clipChannel, clipPDU(t, flags, data))
}

// formatList is our list: Unicode text when we have some, else nothing.
func (c *Client) formatList() []byte {
	c.clip.mu.Lock()
	has := c.clip.text != ""
	long := c.clip.longNames
	c.clip.mu.Unlock()
	if !has {
		return nil
	}
	if long {
		return append(le32(cfUnicodeText), 0, 0)
	}
	return append(le32(cfUnicodeText), make([]byte, 32)...)
}

func (c *Client) clipMessage(m []byte) {
	if len(m) < 8 {
		return
	}
	t := binary.LittleEndian.Uint16(m)
	flags := binary.LittleEndian.Uint16(m[2:])
	n := int(binary.LittleEndian.Uint32(m[4:]))
	d := m[8:]
	if n < len(d) {
		d = d[:n]
	}
	switch t {
	case cbClipCaps:
		// General capability set: version, flags (long format names 0x2).
		if len(d) >= 16 && binary.LittleEndian.Uint32(d[12:])&0x2 != 0 {
			c.clip.mu.Lock()
			c.clip.longNames = true
			c.clip.mu.Unlock()
		}
	case cbMonitorReady:
		caps := append(append(le16(1), le16(0)...), append(append(le16(1), le16(12)...), append(le32(2), le32(0x2)...)...)...)
		c.clipSend(cbClipCaps, 0, caps)
		c.clipSend(cbFormatList, 0, c.formatList())
	case cbFormatList:
		c.clipSend(cbFormatListResp, 1, nil)
		// Ask for the text, if there is some.
		want := uint32(0)
		c.clip.mu.Lock()
		long := c.clip.longNames
		c.clip.mu.Unlock()
		for p := d; len(p) >= 4; {
			id := binary.LittleEndian.Uint32(p)
			if id == cfUnicodeText || (id == cfText && want == 0) {
				want = id
			}
			if long {
				p = p[4:]
				for len(p) >= 2 && (p[0] != 0 || p[1] != 0) {
					p = p[2:]
				}
				if len(p) >= 2 {
					p = p[2:]
				}
			} else {
				if len(p) < 36 {
					break
				}
				p = p[36:]
			}
		}
		if want != 0 {
			c.clip.mu.Lock()
			c.clip.asked = want
			c.clip.mu.Unlock()
			c.clipSend(cbDataRequest, 0, le32(want))
		}
	case cbDataResponse:
		if flags&1 == 0 || c.OnClipboard == nil {
			return
		}
		c.clip.mu.Lock()
		asked := c.clip.asked
		c.clip.mu.Unlock()
		var text string
		if asked == cfUnicodeText {
			text = fromUTF16(d)
		} else {
			r := []rune{}
			for _, x := range trimNul(d) {
				r = append(r, rune(x)) // CF_TEXT: Latin-1 is close enough
			}
			text = string(r)
		}
		if text != "" {
			c.OnClipboard(text)
		}
	case cbDataRequest:
		c.clip.mu.Lock()
		text := c.clip.text
		c.clip.mu.Unlock()
		if len(d) >= 4 && binary.LittleEndian.Uint32(d) == cfUnicodeText && text != "" {
			c.clipSend(cbDataResponse, 1, append(utf16le(text), 0, 0))
		} else {
			c.clipSend(cbDataResponse, 2, nil)
		}
	}
}

func trimNul(b []byte) []byte {
	for len(b) > 0 && b[len(b)-1] == 0 {
		b = b[:len(b)-1]
	}
	return b
}

// Clipboard offers text to the remote clipboard: the server asks for it
// when someone pastes there.
func (c *Client) Clipboard(text string) error {
	if c.clip == nil {
		return nil
	}
	c.clip.mu.Lock()
	same := text == c.clip.text && c.clip.offered
	c.clip.text, c.clip.offered = text, true
	c.clip.mu.Unlock()
	if same || text == "" {
		return nil
	}
	return c.sendChannel(c.clipChannel, clipPDU(cbFormatList, 0, c.formatList()))
}

// HasClipboard says whether the server agreed to the clipboard channel.
func (c *Client) HasClipboard() bool { return c.clip != nil }

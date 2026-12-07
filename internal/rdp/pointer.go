// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package rdp

import (
	"encoding/binary"
	"image"
)

type ptrKind int

const (
	ptrHidden ptrKind = iota
	ptrDefault
	ptrColor  // 24 bits
	ptrNew    // with its own bits per pixel
	ptrCached // from the cache
	ptrLarge  // up to 384x384
	ptrIgnore
)

// slowPointer maps the message type of a slow-path pointer update.
func slowPointer(t uint16) ptrKind {
	switch t {
	case 1:
		return ptrHidden // system pointer: refined in pointer()
	case 6:
		return ptrColor
	case 7:
		return ptrCached
	case 8:
		return ptrNew
	case 9:
		return ptrLarge
	}
	return ptrIgnore
}

func (c *Client) pointer(kind ptrKind, d []byte) {
	if c.OnCursor == nil {
		return
	}
	switch kind {
	case ptrHidden:
		// A slow-path system pointer says which: 0 hidden, 0x7f00 default.
		if len(d) >= 4 && binary.LittleEndian.Uint32(d) == 0x7f00 {
			c.OnCursor(nil)
			return
		}
		c.OnCursor(&Cursor{})
	case ptrDefault:
		c.OnCursor(nil)
	case ptrCached:
		if len(d) >= 2 {
			if cur, ok := c.pointers[binary.LittleEndian.Uint16(d)]; ok {
				c.OnCursor(cur)
			}
		}
	case ptrColor:
		if cur := decodePointer(24, d, false); cur != nil {
			c.cache(cur)
			c.OnCursor(cur)
		}
	case ptrNew, ptrLarge:
		if len(d) < 2 {
			return
		}
		if cur := decodePointer(int(binary.LittleEndian.Uint16(d)), d[2:], kind == ptrLarge); cur != nil {
			c.cache(cur)
			c.OnCursor(cur)
		}
	}
}

func (c *Client) cache(cur *Cursor) {
	if cur.cacheIndexOk && len(c.pointers) < 64 {
		c.pointers[cur.cacheIndex] = cur
	} else if cur.cacheIndexOk {
		c.pointers = map[uint16]*Cursor{cur.cacheIndex: cur}
	}
}

// decodePointer reads TS_COLORPOINTERATTRIBUTE (or the large one): the
// XOR mask in bpp bits and the 1-bit AND mask, both bottom-up with rows
// padded to 2 bytes.
func decodePointer(bpp int, d []byte, large bool) *Cursor {
	var idx, hx, hy, w, h, andLen, xorLen int
	u := func(at int) int { return int(binary.LittleEndian.Uint16(d[at:])) }
	if large {
		if len(d) < 18 {
			return nil
		}
		idx, hx, hy, w, h = u(0), u(2), u(4), u(6), u(8)
		andLen = int(binary.LittleEndian.Uint32(d[10:]))
		xorLen = int(binary.LittleEndian.Uint32(d[14:]))
		d = d[18:]
	} else {
		if len(d) < 14 {
			return nil
		}
		idx, hx, hy, w, h, andLen, xorLen = u(0), u(2), u(4), u(6), u(8), u(10), u(12)
		d = d[14:]
	}
	if w == 0 || h == 0 || w > 384 || h > 384 || xorLen+andLen > len(d) {
		return nil
	}
	xor, and := d[:xorLen], d[xorLen:xorLen+andLen]
	xorStride := ((w*bpp + 15) / 16) * 2
	andStride := ((w + 15) / 16) * 2
	if xorStride*h > len(xor) {
		return nil
	}
	hasAnd := andStride*h <= len(and)
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	alpha := false
	for y := 0; y < h; y++ {
		row := h - 1 - y // bottom-up
		if bpp == 1 {
			row = y
		}
		for x := 0; x < w; x++ {
			var r, g, b, a byte
			xr := xor[row*xorStride:]
			switch bpp {
			case 32:
				b, g, r, a = xr[x*4], xr[x*4+1], xr[x*4+2], xr[x*4+3]
			case 24:
				b, g, r, a = xr[x*3], xr[x*3+1], xr[x*3+2], 255
			case 16, 15:
				r, g, b, _ = rgb(uint32(binary.LittleEndian.Uint16(xr[x*2:])), bpp)
				a = 255
			case 1:
				if xr[x/8]&(0x80>>(x%8)) != 0 {
					r, g, b = 255, 255, 255
				}
				a = 255
			default:
				return nil
			}
			if bpp == 32 && a != 0 {
				alpha = true
			}
			andBit := false
			if hasAnd {
				arow := and[(h-1-y)*andStride:]
				if bpp == 1 {
					arow = and[y*andStride:]
				}
				andBit = arow[x/8]&(0x80>>(x%8)) != 0
			}
			if bpp != 32 {
				switch {
				case andBit && r|g|b == 0:
					a = 0 // transparent
				case andBit:
					r, g, b, a = 0, 0, 0, 255 // inverted: shown black
				}
			}
			o := img.PixOffset(x, y)
			img.Pix[o], img.Pix[o+1], img.Pix[o+2], img.Pix[o+3] = r, g, b, a
		}
	}
	if bpp == 32 && !alpha {
		// No alpha: the AND mask says what shows.
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				o := img.PixOffset(x, y)
				andBit := hasAnd && and[(h-1-y)*andStride+x/8]&(0x80>>(x%8)) != 0
				if !andBit {
					img.Pix[o+3] = 255
				}
			}
		}
	}
	// Straight alpha to the premultiplied form image.RGBA uses.
	for o := 0; o < len(img.Pix); o += 4 {
		if a := img.Pix[o+3]; a != 255 {
			img.Pix[o] = byte(int(img.Pix[o]) * int(a) / 255)
			img.Pix[o+1] = byte(int(img.Pix[o+1]) * int(a) / 255)
			img.Pix[o+2] = byte(int(img.Pix[o+2]) * int(a) / 255)
		}
	}
	return &Cursor{Image: img, HotX: min(hx, w-1), HotY: min(hy, h-1), cacheIndex: uint16(idx), cacheIndexOk: true}
}

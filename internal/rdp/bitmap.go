// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package rdp

// Bitmap updates and the interleaved RLE compression of [MS-RDPBCGR]
// section 2.2.9.1.1.3.1.2.4 (15, 16 and 24 bits per pixel). Bitmaps are
// stored bottom-up.

import (
	"encoding/binary"
	"errors"
	"fmt"
	"image"
)

// bitmapUpdate draws TS_BITMAP_DATA rectangles (after the update type).
func (c *Client) bitmapUpdate(b []byte) error {
	if len(b) < 2 {
		return nil
	}
	n := int(binary.LittleEndian.Uint16(b))
	b = b[2:]
	var dirty []image.Rectangle
	for i := 0; i < n; i++ {
		if len(b) < 18 {
			return errors.New("RDP: short bitmap update")
		}
		u := func(at int) int { return int(binary.LittleEndian.Uint16(b[at:])) }
		left, top, right, bottom := u(0), u(2), u(4), u(6)
		w, h, bpp, flags, size := u(8), u(10), u(12), u(14), u(16)
		if 18+size > len(b) {
			return errors.New("RDP: bitmap longer than its update")
		}
		data := b[18 : 18+size]
		b = b[18+size:]
		if w == 0 || h == 0 || w > 8192 || h > 8192 {
			continue
		}
		var px []uint32
		var err error
		if flags&1 != 0 {
			if flags&0x400 == 0 && len(data) >= 8 {
				data = data[8:]
			}
			px, err = decodeRLE(data, w, h, bpp)
		} else {
			px, err = rawPixels(data, w, h, bpp)
		}
		if err != nil {
			return fmt.Errorf("RDP bitmap (%d bits): %w", bpp, err)
		}
		r := image.Rect(left, top, right+1, bottom+1)
		c.blit(r, px, w, h, bpp)
		dirty = append(dirty, r)
	}
	if len(dirty) > 0 && c.OnUpdate != nil {
		c.OnUpdate(dirty)
	}
	return nil
}

// blit copies bottom-up pixels into the screen at r.
func (c *Client) blit(r image.Rectangle, px []uint32, w, h, bpp int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	scr := image.Rect(0, 0, c.width, c.height)
	cw := min(r.Dx(), w)
	ch := min(r.Dy(), h)
	for y := 0; y < ch; y++ {
		dy := r.Min.Y + y
		if dy < 0 || dy >= scr.Max.Y {
			continue
		}
		src := px[(h-1-y)*w:]
		for x := 0; x < cw; x++ {
			dx := r.Min.X + x
			if dx < 0 || dx >= scr.Max.X {
				continue
			}
			o := (dy*c.width + dx) * 4
			c.fb[o], c.fb[o+1], c.fb[o+2], c.fb[o+3] = rgb(src[x], bpp)
		}
	}
}

// rgb turns a pixel value into R, G, B, 255.
func rgb(p uint32, bpp int) (byte, byte, byte, byte) {
	switch bpp {
	case 15:
		r, g, b := byte(p>>10&0x1f), byte(p>>5&0x1f), byte(p&0x1f)
		return r<<3 | r>>2, g<<3 | g>>2, b<<3 | b>>2, 255
	case 16:
		r, g, b := byte(p>>11&0x1f), byte(p>>5&0x3f), byte(p&0x1f)
		return r<<3 | r>>2, g<<2 | g>>4, b<<3 | b>>2, 255
	}
	return byte(p >> 16), byte(p >> 8), byte(p), 255
}

func bytesPer(bpp int) (int, error) {
	switch bpp {
	case 15, 16:
		return 2, nil
	case 24:
		return 3, nil
	case 32:
		return 4, nil
	}
	return 0, fmt.Errorf("%d bits per pixel are not supported", bpp)
}

func readPixel(b []byte, n int) uint32 {
	switch n {
	case 2:
		return uint32(binary.LittleEndian.Uint16(b))
	case 3:
		return uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16
	}
	return binary.LittleEndian.Uint32(b) & 0xffffff
}

// rawPixels reads an uncompressed bitmap (rows padded to 4 bytes).
func rawPixels(b []byte, w, h, bpp int) ([]uint32, error) {
	n, err := bytesPer(bpp)
	if err != nil {
		return nil, err
	}
	stride := (w*n + 3) &^ 3
	if len(b) < stride*(h-1)+w*n {
		return nil, errors.New("short uncompressed bitmap")
	}
	px := make([]uint32, w*h)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			px[y*w+x] = readPixel(b[y*stride+x*n:], n)
		}
	}
	return px, nil
}

// RLE order codes.
const (
	rleBgRun          = 0x0
	rleFgRun          = 0x1
	rleFgBgImage      = 0x2
	rleColorRun       = 0x3
	rleColorImage     = 0x4
	rleSetFgFgRun     = 0xc
	rleSetFgFgBgImage = 0xd
	rleDitheredRun    = 0xe

	rleMegaBgRun          = 0xf0
	rleMegaFgRun          = 0xf1
	rleMegaFgBgImage      = 0xf2
	rleMegaColorRun       = 0xf3
	rleMegaColorImage     = 0xf4
	rleMegaSetFgRun       = 0xf6
	rleMegaSetFgBgImage   = 0xf7
	rleMegaDitheredRun    = 0xf8
	rleSpecialFgBg1       = 0xf9
	rleSpecialFgBg2       = 0xfa
	rleSpecialWhite       = 0xfd
	rleSpecialBlack       = 0xfe
	rleMaskSpecialFgBg1   = 0x03
	rleMaskSpecialFgBg2   = 0x05
	rleMaskRegularRunLen  = 0x1f
	rleMaskLiteRunLen     = 0x0f
	errRLEShortText       = "short RLE data"
	errRLEOverflowText    = "RLE data runs past the bitmap"
	errRLEUnknownCodeText = "unknown RLE order"
)

func rleCode(h byte) byte {
	switch {
	case h&0xc0 != 0xc0:
		return h >> 5
	case h&0xf0 == 0xf0:
		return h
	}
	return h >> 4
}

// decodeRLE decompresses an interleaved RLE bitmap into w*h pixel values,
// bottom-up like the source.
func decodeRLE(src []byte, w, h, bpp int) ([]uint32, error) {
	n, err := bytesPer(bpp)
	if err != nil || n == 4 {
		return nil, fmt.Errorf("RLE with %d bits per pixel is not supported", bpp)
	}
	white := uint32(0xffff)
	if n == 3 {
		white = 0xffffff
	}
	out := make([]uint32, w*h)
	d := 0 // next pixel
	fg := white
	insertFg := false
	first := true // the first line has nothing above it
	i := 0
	short := errors.New(errRLEShortText)
	over := errors.New(errRLEOverflowText)
	pix := func() (uint32, error) {
		if i+n > len(src) {
			return 0, short
		}
		p := readPixel(src[i:], n)
		i += n
		return p, nil
	}
	put := func(p uint32) error {
		if d >= len(out) {
			return over
		}
		out[d] = p
		d++
		return nil
	}
	above := func() uint32 {
		if first || d < w {
			return 0
		}
		return out[d-w]
	}
	fgbg := func(mask byte, bits int) error {
		for k := 0; k < bits; k++ {
			var p uint32
			if first {
				if mask&(1<<k) != 0 {
					p = fg
				}
			} else {
				p = above()
				if mask&(1<<k) != 0 {
					p ^= fg
				}
			}
			if err := put(p); err != nil {
				return err
			}
		}
		return nil
	}
	for i < len(src) {
		if first && d >= w {
			first = false
			insertFg = false
		}
		hdr := src[i]
		code := rleCode(hdr)
		// The run length.
		run := 0
		adv := 1
		switch code {
		case rleFgBgImage:
			run = int(hdr & rleMaskRegularRunLen)
			if run == 0 {
				if i+1 >= len(src) {
					return nil, short
				}
				run = int(src[i+1]) + 1
				adv++
			} else {
				run *= 8
			}
		case rleSetFgFgBgImage:
			run = int(hdr & rleMaskLiteRunLen)
			if run == 0 {
				if i+1 >= len(src) {
					return nil, short
				}
				run = int(src[i+1]) + 1
				adv++
			} else {
				run *= 8
			}
		case rleBgRun, rleFgRun, rleColorRun, rleColorImage:
			run = int(hdr & rleMaskRegularRunLen)
			if run == 0 {
				if i+1 >= len(src) {
					return nil, short
				}
				run = int(src[i+1]) + 32
				adv++
			}
		case rleSetFgFgRun, rleDitheredRun:
			run = int(hdr & rleMaskLiteRunLen)
			if run == 0 {
				if i+1 >= len(src) {
					return nil, short
				}
				run = int(src[i+1]) + 16
				adv++
			}
		case rleMegaBgRun, rleMegaFgRun, rleMegaFgBgImage, rleMegaColorRun, rleMegaColorImage,
			rleMegaSetFgRun, rleMegaSetFgBgImage, rleMegaDitheredRun:
			if i+2 >= len(src) {
				return nil, short
			}
			run = int(binary.LittleEndian.Uint16(src[i+1:]))
			adv += 2
		}
		i += adv

		if code == rleBgRun || code == rleMegaBgRun {
			if insertFg {
				p := fg
				if !first {
					p = above() ^ fg
				}
				if err := put(p); err != nil {
					return nil, err
				}
				run--
			}
			for ; run > 0; run-- {
				if err := put(above()); err != nil {
					return nil, err
				}
			}
			insertFg = true
			continue
		}
		insertFg = false
		switch code {
		case rleFgRun, rleMegaFgRun, rleSetFgFgRun, rleMegaSetFgRun:
			if code == rleSetFgFgRun || code == rleMegaSetFgRun {
				if fg, err = pix(); err != nil {
					return nil, err
				}
			}
			for ; run > 0; run-- {
				p := fg
				if !first {
					p = above() ^ fg
				}
				if err := put(p); err != nil {
					return nil, err
				}
			}
		case rleDitheredRun, rleMegaDitheredRun:
			a, err := pix()
			if err != nil {
				return nil, err
			}
			b, err := pix()
			if err != nil {
				return nil, err
			}
			for ; run > 0; run-- {
				if err := put(a); err != nil {
					return nil, err
				}
				if err := put(b); err != nil {
					return nil, err
				}
			}
		case rleColorRun, rleMegaColorRun:
			a, err := pix()
			if err != nil {
				return nil, err
			}
			for ; run > 0; run-- {
				if err := put(a); err != nil {
					return nil, err
				}
			}
		case rleFgBgImage, rleMegaFgBgImage, rleSetFgFgBgImage, rleMegaSetFgBgImage:
			if code == rleSetFgFgBgImage || code == rleMegaSetFgBgImage {
				if fg, err = pix(); err != nil {
					return nil, err
				}
			}
			for run > 0 {
				if i >= len(src) {
					return nil, short
				}
				bits := min(run, 8)
				if err := fgbg(src[i], bits); err != nil {
					return nil, err
				}
				i++
				run -= bits
			}
		case rleColorImage, rleMegaColorImage:
			for ; run > 0; run-- {
				p, err := pix()
				if err != nil {
					return nil, err
				}
				if err := put(p); err != nil {
					return nil, err
				}
			}
		case rleSpecialFgBg1:
			if err := fgbg(rleMaskSpecialFgBg1, 8); err != nil {
				return nil, err
			}
		case rleSpecialFgBg2:
			if err := fgbg(rleMaskSpecialFgBg2, 8); err != nil {
				return nil, err
			}
		case rleSpecialWhite:
			if err := put(white); err != nil {
				return nil, err
			}
		case rleSpecialBlack:
			if err := put(0); err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("%s %#x", errRLEUnknownCodeText, hdr)
		}
	}
	return out, nil
}

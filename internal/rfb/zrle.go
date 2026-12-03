// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package rfb

import (
	"bufio"
	"compress/zlib"
	"errors"
	"fmt"
	"image"
	"io"
)

// zrleSource holds the compressed bytes of the rectangles so far. ZRLE uses
// one zlib stream for the whole connection, and each rectangle ends with a
// flush, so the decompressor may leave a few bytes for the next one. It is a
// flate.Reader, so zlib reads it byte by byte and never ahead.
type zrleSource struct{ b []byte }

var errZRLEShort = errors.New("the ZRLE picture data ran out")

func (s *zrleSource) Read(p []byte) (int, error) {
	if len(s.b) == 0 {
		return 0, errZRLEShort
	}
	n := copy(p, s.b)
	s.b = s.b[n:]
	return n, nil
}

func (s *zrleSource) ReadByte() (byte, error) {
	if len(s.b) == 0 {
		return 0, errZRLEShort
	}
	c := s.b[0]
	s.b = s.b[1:]
	return c, nil
}

type zrleReader struct {
	src zrleSource
	zr  io.ReadCloser
	r   *bufio.Reader
}

func (z *zrleReader) byte() (byte, error) { return z.r.ReadByte() }

func (z *zrleReader) cpixel() ([4]byte, error) {
	var b [3]byte
	if _, err := io.ReadFull(z.r, b[:]); err != nil {
		return [4]byte{}, err
	}
	return [4]byte{b[0], b[1], b[2], 255}, nil
}

// runLength reads a ZRLE run length: bytes added up until one is not 255.
func (z *zrleReader) runLength() (int, error) {
	n := 1
	for {
		b, err := z.byte()
		if err != nil {
			return 0, err
		}
		n += int(b)
		if b != 255 {
			return n, nil
		}
		if n > 1<<24 {
			return 0, errors.New("a ZRLE run is too long")
		}
	}
}

func (c *Client) zrle(r image.Rectangle) error {
	var n uint32
	if err := c.read(&n); err != nil {
		return err
	}
	data, err := c.readBytes(int(n))
	if err != nil {
		return err
	}
	if c.zr == nil {
		c.zr = &zrleReader{}
	}
	z := c.zr
	z.src.b = append(z.src.b, data...)
	if z.zr == nil {
		if z.zr, err = zlib.NewReader(&z.src); err != nil {
			return fmt.Errorf("ZRLE: %w", err)
		}
		z.r = bufio.NewReaderSize(z.zr, 16<<10)
	}
	for ty := r.Min.Y; ty < r.Max.Y; ty += 64 {
		for tx := r.Min.X; tx < r.Max.X; tx += 64 {
			tile := image.Rect(tx, ty, min(tx+64, r.Max.X), min(ty+64, r.Max.Y))
			if err := c.zrleTile(z, tile); err != nil {
				return fmt.Errorf("ZRLE: %w", err)
			}
		}
	}
	// Drop what the decompressor has used, keep the rest.
	if len(z.src.b) == 0 {
		z.src.b = nil
	}
	return nil
}

func (c *Client) zrleTile(z *zrleReader, tile image.Rectangle) error {
	sub, err := z.byte()
	if err != nil {
		return err
	}
	w, h := tile.Dx(), tile.Dy()
	px := make([][4]byte, w*h)
	switch {
	case sub == 0: // raw
		for i := range px {
			if px[i], err = z.cpixel(); err != nil {
				return err
			}
		}
	case sub == 1: // one colour
		col, err := z.cpixel()
		if err != nil {
			return err
		}
		for i := range px {
			px[i] = col
		}
	case sub <= 16: // packed palette
		pal := make([][4]byte, sub)
		for i := range pal {
			if pal[i], err = z.cpixel(); err != nil {
				return err
			}
		}
		bits := 4
		switch {
		case sub == 2:
			bits = 1
		case sub <= 4:
			bits = 2
		}
		mask := byte(1<<bits - 1)
		for y := 0; y < h; y++ {
			var cur byte
			left := 0
			for x := 0; x < w; x++ {
				if left == 0 {
					if cur, err = z.byte(); err != nil {
						return err
					}
					left = 8
				}
				left -= bits
				i := (cur >> left) & mask
				if int(i) >= len(pal) {
					return errors.New("a palette index is out of range")
				}
				px[y*w+x] = pal[i]
			}
		}
	case sub == 128: // plain runs
		for i := 0; i < len(px); {
			col, err := z.cpixel()
			if err != nil {
				return err
			}
			n, err := z.runLength()
			if err != nil {
				return err
			}
			if i+n > len(px) {
				return errors.New("a run goes past its tile")
			}
			for ; n > 0; n-- {
				px[i] = col
				i++
			}
		}
	case sub >= 130: // palette runs
		pal := make([][4]byte, int(sub)-128)
		for i := range pal {
			if pal[i], err = z.cpixel(); err != nil {
				return err
			}
		}
		for i := 0; i < len(px); {
			b, err := z.byte()
			if err != nil {
				return err
			}
			idx, n := int(b&127), 1
			if b&128 != 0 {
				if n, err = z.runLength(); err != nil {
					return err
				}
			}
			if idx >= len(pal) {
				return errors.New("a palette index is out of range")
			}
			if i+n > len(px) {
				return errors.New("a run goes past its tile")
			}
			for ; n > 0; n-- {
				px[i] = pal[idx]
				i++
			}
		}
	default:
		return fmt.Errorf("unknown tile type %d", sub)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for y := 0; y < h; y++ {
		row := ((tile.Min.Y+y)*c.width + tile.Min.X) * 4
		for x := 0; x < w; x++ {
			copy(c.fb[row+x*4:], px[y*w+x][:])
		}
	}
	return nil
}

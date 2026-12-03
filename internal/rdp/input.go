// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package rdp

import (
	"encoding/binary"
	"errors"
	"unicode/utf16"
)

// Scan codes (set 1) by KeyboardEvent.code; 0xe000 marks an extended key.
var scancodes = map[string]uint16{
	"Escape": 0x01, "Digit1": 0x02, "Digit2": 0x03, "Digit3": 0x04, "Digit4": 0x05, "Digit5": 0x06,
	"Digit6": 0x07, "Digit7": 0x08, "Digit8": 0x09, "Digit9": 0x0a, "Digit0": 0x0b, "Minus": 0x0c,
	"Equal": 0x0d, "Backspace": 0x0e, "Tab": 0x0f, "KeyQ": 0x10, "KeyW": 0x11, "KeyE": 0x12,
	"KeyR": 0x13, "KeyT": 0x14, "KeyY": 0x15, "KeyU": 0x16, "KeyI": 0x17, "KeyO": 0x18, "KeyP": 0x19,
	"BracketLeft": 0x1a, "BracketRight": 0x1b, "Enter": 0x1c, "ControlLeft": 0x1d, "KeyA": 0x1e,
	"KeyS": 0x1f, "KeyD": 0x20, "KeyF": 0x21, "KeyG": 0x22, "KeyH": 0x23, "KeyJ": 0x24, "KeyK": 0x25,
	"KeyL": 0x26, "Semicolon": 0x27, "Quote": 0x28, "Backquote": 0x29, "ShiftLeft": 0x2a,
	"Backslash": 0x2b, "KeyZ": 0x2c, "KeyX": 0x2d, "KeyC": 0x2e, "KeyV": 0x2f, "KeyB": 0x30,
	"KeyN": 0x31, "KeyM": 0x32, "Comma": 0x33, "Period": 0x34, "Slash": 0x35, "ShiftRight": 0x36,
	"NumpadMultiply": 0x37, "AltLeft": 0x38, "Space": 0x39, "CapsLock": 0x3a, "F1": 0x3b, "F2": 0x3c,
	"F3": 0x3d, "F4": 0x3e, "F5": 0x3f, "F6": 0x40, "F7": 0x41, "F8": 0x42, "F9": 0x43, "F10": 0x44,
	"NumLock": 0x45, "ScrollLock": 0x46, "Numpad7": 0x47, "Numpad8": 0x48, "Numpad9": 0x49,
	"NumpadSubtract": 0x4a, "Numpad4": 0x4b, "Numpad5": 0x4c, "Numpad6": 0x4d, "NumpadAdd": 0x4e,
	"Numpad1": 0x4f, "Numpad2": 0x50, "Numpad3": 0x51, "Numpad0": 0x52, "NumpadDecimal": 0x53,
	"IntlBackslash": 0x56, "F11": 0x57, "F12": 0x58, "NumpadEqual": 0x59, "F13": 0x64, "F14": 0x65,
	"F15": 0x66, "F16": 0x67, "F17": 0x68, "F18": 0x69, "F19": 0x6a, "F20": 0x6b, "F21": 0x6c,
	"F22": 0x6d, "F23": 0x6e, "F24": 0x76, "IntlRo": 0x73, "IntlYen": 0x7d, "NumpadComma": 0x7e,
	"NumpadEnter": 0xe01c, "ControlRight": 0xe01d, "NumpadDivide": 0xe035, "PrintScreen": 0xe037,
	"AltRight": 0xe038, "Home": 0xe047, "ArrowUp": 0xe048, "PageUp": 0xe049, "ArrowLeft": 0xe04b,
	"ArrowRight": 0xe04d, "End": 0xe04f, "ArrowDown": 0xe050, "PageDown": 0xe051, "Insert": 0xe052,
	"Delete": 0xe053, "MetaLeft": 0xe05b, "MetaRight": 0xe05c, "OSLeft": 0xe05b, "OSRight": 0xe05c,
	"ContextMenu": 0xe05d,
}

// fastInput sends fast-path input events.
func (c *Client) fastInput(n int, events []byte) error {
	b := []byte{byte(n << 2)}
	l := 2 + len(events)
	if l > 0x7f {
		l++
		b = append(b, 0x80|byte(l>>8), byte(l))
	} else {
		b = append(b, byte(l))
	}
	return c.write(append(b, events...))
}

func scanEvent(code uint16, release bool) []byte {
	flags := byte(0)
	if release {
		flags |= 1
	}
	if code&0xe000 == 0xe000 {
		flags |= 2
	}
	return []byte{flags, byte(code)}
}

// Key presses (down) or releases a key named by KeyboardEvent.code. It
// says whether the key is known.
func (c *Client) Key(code string, down bool) (bool, error) {
	if code == "Pause" {
		// Pause is Ctrl+NumLock with the "extended 1" prefix.
		var ev []byte
		if down {
			ev = []byte{0x04, 0x1d, 0x00, 0x45}
		} else {
			ev = []byte{0x05, 0x1d, 0x01, 0x45}
		}
		return true, c.fastInput(2, ev)
	}
	sc, ok := scancodes[code]
	if !ok {
		return false, nil
	}
	return true, c.fastInput(1, scanEvent(sc, !down))
}

// Unicode types one UTF-16 code unit (pressed and released).
func (c *Client) unicode(u uint16) []byte {
	return []byte{0x4 << 5, byte(u), byte(u >> 8), 0x4<<5 | 1, byte(u), byte(u >> 8)}
}

// Type types text: characters as Unicode, line ends and tabs as keys.
func (c *Client) Type(text string) error {
	var ev []byte
	n := 0
	flush := func() error {
		if n == 0 {
			return nil
		}
		err := c.fastInput(n, ev)
		ev, n = ev[:0], 0
		return err
	}
	for _, r := range text {
		switch r {
		case '\r', '\n':
			ev = append(ev, scanEvent(0x1c, false)...)
			ev = append(ev, scanEvent(0x1c, true)...)
		case '\t':
			ev = append(ev, scanEvent(0x0f, false)...)
			ev = append(ev, scanEvent(0x0f, true)...)
		default:
			for _, u := range utf16.Encode([]rune{r}) {
				ev = append(ev, c.unicode(u)...)
			}
			if r > 0xffff {
				n += 2
			}
		}
		n += 2
		if n >= 11 {
			if err := flush(); err != nil {
				return err
			}
		}
	}
	return flush()
}

// Sync sets the lock keys: 1 Scroll Lock, 2 Num Lock, 4 Caps Lock.
func (c *Client) Sync(locks int) error {
	return c.fastInput(1, []byte{0x3<<5 | byte(locks&0x7)})
}

func mouseEvent(flags uint16, x, y int) []byte {
	b := []byte{0x1 << 5}
	b = binary.LittleEndian.AppendUint16(b, flags)
	b = binary.LittleEndian.AppendUint16(b, uint16(max(0, x)))
	return binary.LittleEndian.AppendUint16(b, uint16(max(0, y)))
}

// Pointer moves the mouse; buttons is a bit mask: 1 left, 2 middle,
// 4 right, 8 and 16 the wheel up and down (a click of the wheel each time
// the bit is set).
func (c *Client) Pointer(x, y, buttons int) error {
	const (
		move    = 0x0800
		down    = 0x8000
		button1 = 0x1000 // left
		button2 = 0x2000 // right
		button3 = 0x4000 // middle
		wheel   = 0x0200
		wheelN  = 0x0100
	)
	var ev []byte
	n := 0
	prev := c.buttons
	for _, b := range []struct{ bit, flag int }{{1, button1}, {2, button3}, {4, button2}} {
		if (prev^buttons)&b.bit != 0 {
			f := uint16(b.flag)
			if buttons&b.bit != 0 {
				f |= down
			}
			ev = append(ev, mouseEvent(f, x, y)...)
			n++
		}
	}
	if buttons&8 != 0 && prev&8 == 0 {
		ev = append(ev, mouseEvent(wheel|0x78, x, y)...)
		n++
	}
	if buttons&16 != 0 && prev&16 == 0 {
		ev = append(ev, mouseEvent(wheel|wheelN|0x88, x, y)...)
		n++
	}
	c.buttons = buttons
	if n == 0 {
		ev, n = mouseEvent(move, x, y), 1
	}
	return c.fastInput(n, ev)
}

// Refresh asks for the whole screen again.
func (c *Client) Refresh() error {
	w, h := c.Size()
	if w == 0 {
		return errors.New("no screen yet")
	}
	d := []byte{1, 0, 0, 0}
	d = append(d, le16(0)...)
	d = append(d, le16(0)...)
	d = append(d, le16(w-1)...)
	d = append(d, le16(h-1)...)
	return c.sendData(0x21, d)
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

// Package quickunlock keeps the vault key in the system's key store and
// gives it back after Windows Hello or Touch ID confirms the user. The
// master password still opens the vault; this only saves typing it.
//
// Windows: the key is encrypted with DPAPI for the current user (a file in
// the local data folder), and Windows Hello (UserConsentVerifier) confirms
// each use. macOS: the key is a keychain item of the login keychain, and
// Touch ID (or the Mac's password) confirms each use (LocalAuthentication).
package quickunlock

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"path/filepath"
)

// Logf writes the steps of a request to the log; YACM sets it.
var Logf = func(format string, args ...any) {}

// Errors.
var (
	ErrUnsupported = errors.New("not available on this system")
	ErrCanceled    = errors.New("canceled")
	ErrNotSet      = errors.New("not turned on for this vault")
)

// Store is the system's key store with its confirmation.
type Store interface {
	// Name is what the user knows it as: "Windows Hello", "Touch ID".
	Name() string
	// Available says whether it can be used now, and if not, why.
	Available() (bool, string)
	// Has says whether a key is kept for id.
	Has(id string) bool
	// Verify asks the user to confirm (reason is shown).
	Verify(reason string) error
	// Save keeps key for id.
	Save(id string, key []byte) error
	// Load returns the key for id after the user confirms.
	Load(id string, reason string) ([]byte, error)
	// Delete forgets the key for id.
	Delete(id string) error
}

// ID names a vault file in the key store.
func ID(vaultPath string) string {
	if p, err := filepath.Abs(vaultPath); err == nil {
		vaultPath = p
	}
	h := sha256.Sum256([]byte("yacm vault " + vaultPath))
	return hex.EncodeToString(h[:12])
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package core

// Unlocking the vault with Windows Hello or Touch ID: the system's key
// store keeps the vault key, and Hello or Touch ID confirms each use. The
// master password still opens the vault, and a new master password needs
// it once on each computer.

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"

	"github.com/yacm-app/yacm/internal/applog"
	"github.com/yacm-app/yacm/internal/quickunlock"
	"github.com/yacm-app/yacm/internal/vault"
)

// newQuickUnlock is the system's key store; tests replace it.
var newQuickUnlock = quickunlock.New

func init() { quickunlock.Logf = applog.Infof }

type quickState struct {
	once  sync.Once
	store quickunlock.Store
	// stale: the kept key no longer opened the vault; the next unlock with
	// the master password keeps the new key.
	stale atomic.Bool
}

func (a *App) quickStore() quickunlock.Store {
	a.quick.once.Do(func() {
		dir := a.loc.Default
		if dir == "" {
			dir = a.dataDir
		}
		a.quick.store = newQuickUnlock(dir)
	})
	return a.quick.store
}

func (a *App) vaultID() string { return quickunlock.ID(filepath.Join(a.dataDir, "vault.json")) }

// quickPending marks a request to Windows Hello or Touch ID that has not
// come back. When YACM ended during one, the next start does not ask at
// once, so the master password still gets in.
func (a *App) quickPending() string {
	dir := a.loc.Default
	if dir == "" {
		dir = a.dataDir
	}
	return filepath.Join(dir, "quick-unlock-pending")
}

// quickAsk runs a request to Windows Hello or Touch ID with the mark set.
func (a *App) quickAsk(f func() error) error {
	p := a.quickPending()
	_ = os.WriteFile(p, nil, 0o600)
	err := f()
	_ = os.Remove(p)
	return err
}

// QuickUnlockInfo tells the settings and the lock screen about Windows
// Hello or Touch ID.
type QuickUnlockInfo struct {
	Supported bool   `json:"supported"` // this system has it at all
	Name      string `json:"name"`      // "Windows Hello", "Touch ID"
	Available bool   `json:"available"` // set up and usable now
	Reason    string `json:"reason"`    // why not
	Enabled   bool   `json:"enabled"`   // a key is kept for this vault
	// Interrupted: YACM ended while it waited for the last answer.
	Interrupted bool `json:"interrupted"`
}

// QuickUnlockStatus reports whether the vault can be unlocked with Windows
// Hello or Touch ID.
func (a *App) QuickUnlockStatus() QuickUnlockInfo {
	s := a.quickStore()
	if s == nil {
		return QuickUnlockInfo{}
	}
	info := QuickUnlockInfo{Supported: true, Name: s.Name(), Enabled: s.Has(a.vaultID())}
	if _, err := os.Stat(a.quickPending()); err == nil {
		info.Interrupted = true
	}
	info.Available, info.Reason = s.Available()
	return info
}

// EnableQuickUnlock keeps the key of the unlocked vault in the system's key
// store, after Windows Hello or Touch ID confirms the user.
func (a *App) EnableQuickUnlock() error {
	s := a.quickStore()
	if s == nil {
		return quickunlock.ErrUnsupported
	}
	key, err := a.vault.Key()
	if err != nil {
		return errors.New("unlock the vault first")
	}
	defer wipeBytes(key)
	applog.Infof("vault: asking %s to confirm the user", s.Name())
	if err := a.quickAsk(func() error { return s.Verify("turn on unlocking YACM's vault with " + s.Name()) }); err != nil {
		applog.Infof("vault: %s: %v", s.Name(), err)
		return err
	}
	applog.Infof("vault: %s confirmed the user; keeping the key", s.Name())
	if err := s.Save(a.vaultID(), key); err != nil {
		applog.Warnf("vault: keeping the key with %s: %v", s.Name(), err)
		return err
	}
	a.quick.stale.Store(false)
	applog.Infof("vault: %s unlocking turned on", s.Name())
	return nil
}

// DisableQuickUnlock forgets the key kept in the system's key store.
func (a *App) DisableQuickUnlock() error {
	s := a.quickStore()
	if s == nil {
		return nil
	}
	if err := s.Delete(a.vaultID()); err != nil {
		return err
	}
	applog.Infof("vault: %s unlocking turned off", s.Name())
	return nil
}

// QuickUnlockVault opens the vault after Windows Hello or Touch ID
// confirms the user.
func (a *App) QuickUnlockVault() error {
	s := a.quickStore()
	if s == nil {
		return quickunlock.ErrUnsupported
	}
	if a.vault.Unlocked() {
		return nil
	}
	applog.Infof("vault: asking %s to confirm the user", s.Name())
	var key []byte
	err := a.quickAsk(func() (err error) {
		key, err = s.Load(a.vaultID(), "unlock YACM's vault")
		return err
	})
	if err != nil {
		applog.Infof("vault: %s: %v", s.Name(), err)
		if errors.Is(err, quickunlock.ErrCanceled) {
			return errors.New("canceled: enter the master password, or try again")
		}
		return err
	}
	defer wipeBytes(key)
	if err := a.vault.UnlockWithKey(key); err != nil {
		if errors.Is(err, vault.ErrWrongPassword) {
			// The master password was changed (here or elsewhere).
			_ = s.Delete(a.vaultID())
			a.quick.stale.Store(true)
			applog.Warnf("vault: the key kept by %s no longer fits", s.Name())
			return errors.New("the master password was changed: enter it once, and " + s.Name() + " works again")
		}
		return err
	}
	applog.Infof("vault: unlocked with %s", s.Name())
	return nil
}

// keepQuickKey keeps the new key when the kept one went stale, and
// after a change of the master password.
func (a *App) keepQuickKey() {
	s := a.quickStore()
	if s == nil {
		return
	}
	if !a.quick.stale.Load() && !s.Has(a.vaultID()) {
		return
	}
	key, err := a.vault.Key()
	if err != nil {
		return
	}
	defer wipeBytes(key)
	if err := s.Save(a.vaultID(), key); err != nil {
		applog.Warnf("vault: keeping the key for %s: %v", s.Name(), err)
		return
	}
	a.quick.stale.Store(false)
}

func wipeBytes(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

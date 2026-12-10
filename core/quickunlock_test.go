// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package core

import (
	"os"
	"strings"
	"testing"

	"github.com/yacm-app/yacm/internal/quickunlock"
)

type fakeQuick struct {
	keys     map[string][]byte
	confirm  error
	verifies int
	during   func() // runs while the user is asked
}

func (f *fakeQuick) Name() string              { return "Windows Hello" }
func (f *fakeQuick) Available() (bool, string) { return true, "" }
func (f *fakeQuick) Has(id string) bool        { _, ok := f.keys[id]; return ok }
func (f *fakeQuick) Verify(string) error {
	f.verifies++
	if f.during != nil {
		f.during()
	}
	return f.confirm
}
func (f *fakeQuick) Save(id string, key []byte) error {
	f.keys[id] = append([]byte(nil), key...)
	return nil
}
func (f *fakeQuick) Load(id, reason string) ([]byte, error) {
	if err := f.Verify(reason); err != nil {
		return nil, err
	}
	k, ok := f.keys[id]
	if !ok {
		return nil, quickunlock.ErrNotSet
	}
	return append([]byte(nil), k...), nil
}
func (f *fakeQuick) Delete(id string) error { delete(f.keys, id); return nil }

func TestQuickUnlock(t *testing.T) {
	fq := &fakeQuick{keys: map[string][]byte{}}
	old := newQuickUnlock
	newQuickUnlock = func(string) quickunlock.Store { return fq }
	defer func() { newQuickUnlock = old }()

	a := newTestApp(t) // its vault is created and unlocked
	if st := a.QuickUnlockStatus(); !st.Supported || st.Enabled || st.Name != "Windows Hello" {
		t.Fatalf("status %+v", st)
	}
	a.LockVault()
	if err := a.EnableQuickUnlock(); err == nil {
		t.Fatal("turned on with a locked vault")
	}
	if err := a.UnlockVault("test-master-pw"); err != nil {
		t.Fatal(err)
	}
	fq.confirm = quickunlock.ErrCanceled
	if err := a.EnableQuickUnlock(); err == nil || len(fq.keys) != 0 {
		t.Fatalf("turned on without confirmation: %v", err)
	}
	fq.confirm = nil
	if err := a.EnableQuickUnlock(); err != nil {
		t.Fatal(err)
	}
	if !a.QuickUnlockStatus().Enabled {
		t.Fatal("not enabled")
	}
	a.LockVault()
	fq.confirm = quickunlock.ErrCanceled
	if err := a.QuickUnlockVault(); err == nil || a.vault.Unlocked() {
		t.Fatalf("unlocked without confirmation: %v", err)
	}
	fq.confirm = nil
	if err := a.QuickUnlockVault(); err != nil || !a.vault.Unlocked() {
		t.Fatalf("quick unlock: %v", err)
	}

	// A new master password here keeps the new key at once.
	if err := a.ChangeMasterPassword("test-master-pw", "another long password"); err != nil {
		t.Fatal(err)
	}
	a.rekeyWG.Wait()
	a.LockVault()
	if err := a.QuickUnlockVault(); err != nil {
		t.Fatalf("after a password change here: %v", err)
	}

	// Changed on another computer: the key no longer fits, is dropped, and
	// the next unlock with the password keeps the new one.
	for id := range fq.keys {
		fq.keys[id] = make([]byte, 32)
	}
	a.LockVault()
	if err := a.QuickUnlockVault(); err == nil || !strings.Contains(err.Error(), "master password was changed") || len(fq.keys) != 0 {
		t.Fatalf("stale key: %v %v", err, fq.keys)
	}
	if err := a.UnlockVault("another long password"); err != nil {
		t.Fatal(err)
	}
	a.LockVault()
	if err := a.QuickUnlockVault(); err != nil {
		t.Fatalf("after the password unlock: %v", err)
	}

	if err := a.DisableQuickUnlock(); err != nil || a.QuickUnlockStatus().Enabled {
		t.Fatalf("disable: %v", err)
	}
}

// A request YACM did not come back from (Windows Hello ended the process)
// stops the next start from asking at once; an answer clears it.
func TestQuickUnlockInterrupted(t *testing.T) {
	fq := &fakeQuick{keys: map[string][]byte{}}
	old := newQuickUnlock
	newQuickUnlock = func(string) quickunlock.Store { return fq }
	defer func() { newQuickUnlock = old }()

	a := newTestApp(t)
	marked := false
	fq.during = func() { _, err := os.Stat(a.quickPending()); marked = err == nil }
	if err := a.EnableQuickUnlock(); err != nil {
		t.Fatal(err)
	}
	if !marked || a.QuickUnlockStatus().Interrupted {
		t.Fatalf("mark while asking %v, after %v", marked, a.QuickUnlockStatus().Interrupted)
	}
	// YACM ended while asking.
	if err := os.WriteFile(a.quickPending(), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if !a.QuickUnlockStatus().Interrupted {
		t.Fatal("not reported")
	}
	a.LockVault()
	fq.confirm = quickunlock.ErrCanceled
	if err := a.QuickUnlockVault(); err == nil {
		t.Fatal("unlocked")
	}
	if a.QuickUnlockStatus().Interrupted {
		t.Fatal("an answer did not clear it")
	}
}

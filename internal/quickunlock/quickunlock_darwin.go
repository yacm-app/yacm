// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package quickunlock

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework Foundation -framework Security -framework LocalAuthentication
#include <stdlib.h>
#import <Foundation/Foundation.h>
#import <Security/Security.h>
#import <LocalAuthentication/LocalAuthentication.h>

static NSString *const yacmService = @"app.yacm.YACM.vault";

// yacm_la_available: 0 available, otherwise an LAError code (negative).
static int yacm_la_available(int *biometry) {
	LAContext *ctx = [[LAContext alloc] init];
	NSError *err = nil;
	BOOL ok = [ctx canEvaluatePolicy:LAPolicyDeviceOwnerAuthentication error:&err];
	*biometry = 0;
	if ([ctx canEvaluatePolicy:LAPolicyDeviceOwnerAuthenticationWithBiometrics error:nil]) {
		*biometry = 1;
	}
	if (ok) return 0;
	return err ? (int)err.code : -1;
}

// yacm_la_verify asks for Touch ID (or the Mac's password): 0 confirmed,
// otherwise an LAError code (LAErrorUserCancel -2 and so on).
static int yacm_la_verify(const char *reason) {
	LAContext *ctx = [[LAContext alloc] init];
	__block int result = -1;
	dispatch_semaphore_t done = dispatch_semaphore_create(0);
	[ctx evaluatePolicy:LAPolicyDeviceOwnerAuthentication
	    localizedReason:[NSString stringWithUTF8String:reason]
	              reply:^(BOOL success, NSError *error) {
		result = success ? 0 : (error ? (int)error.code : -1);
		dispatch_semaphore_signal(done);
	}];
	dispatch_semaphore_wait(done, DISPATCH_TIME_FOREVER);
	return result;
}

static NSMutableDictionary *yacm_query(const char *account) {
	NSMutableDictionary *q = [NSMutableDictionary dictionary];
	q[(__bridge id)kSecClass] = (__bridge id)kSecClassGenericPassword;
	q[(__bridge id)kSecAttrService] = yacmService;
	q[(__bridge id)kSecAttrAccount] = [NSString stringWithUTF8String:account];
	return q;
}

static int yacm_kc_save(const char *account, const void *data, int len) {
	NSMutableDictionary *q = yacm_query(account);
	SecItemDelete((__bridge CFDictionaryRef)q);
	q[(__bridge id)kSecValueData] = [NSData dataWithBytes:data length:len];
	q[(__bridge id)kSecAttrAccessible] = (__bridge id)kSecAttrAccessibleWhenUnlockedThisDeviceOnly;
	q[(__bridge id)kSecAttrLabel] = @"YACM vault key";
	return (int)SecItemAdd((__bridge CFDictionaryRef)q, NULL);
}

// yacm_kc_load returns a malloc'd copy of the key (free it) or NULL with
// the OSStatus in *status.
static void *yacm_kc_load(const char *account, int *len, int *status) {
	NSMutableDictionary *q = yacm_query(account);
	q[(__bridge id)kSecReturnData] = @YES;
	q[(__bridge id)kSecMatchLimit] = (__bridge id)kSecMatchLimitOne;
	CFTypeRef out = NULL;
	*status = (int)SecItemCopyMatching((__bridge CFDictionaryRef)q, &out);
	if (*status != errSecSuccess || out == NULL) return NULL;
	NSData *d = (__bridge_transfer NSData *)out;
	*len = (int)d.length;
	void *p = malloc(d.length);
	memcpy(p, d.bytes, d.length);
	return p;
}

static int yacm_kc_has(const char *account) {
	NSMutableDictionary *q = yacm_query(account);
	q[(__bridge id)kSecMatchLimit] = (__bridge id)kSecMatchLimitOne;
	return SecItemCopyMatching((__bridge CFDictionaryRef)q, NULL) == errSecSuccess;
}

static int yacm_kc_delete(const char *account) {
	OSStatus s = SecItemDelete((__bridge CFDictionaryRef)yacm_query(account));
	return s == errSecItemNotFound ? 0 : (int)s;
}
*/
import "C"

import (
	"errors"
	"fmt"
	"sync"
	"unsafe"
)

// New returns Touch ID with the login keychain; dir is not used.
func New(dir string) Store { return &touchID{} }

type touchID struct{ mu sync.Mutex }

func (t *touchID) Name() string { return "Touch ID" }

func (t *touchID) Available() (bool, string) {
	var bio C.int
	if code := C.yacm_la_available(&bio); code != 0 {
		return false, laText(int(code))
	}
	return true, ""
}

func (t *touchID) verify(reason string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	cr := C.CString(reason)
	defer C.free(unsafe.Pointer(cr))
	if code := C.yacm_la_verify(cr); code != 0 {
		if code == -2 || code == -4 || code == -9 { // user cancel, system cancel, app cancel
			return ErrCanceled
		}
		return errors.New(laText(int(code)))
	}
	return nil
}

func laText(code int) string {
	switch code {
	case -1:
		return "Touch ID did not confirm"
	case -5:
		return "the Mac has no login password"
	case -6:
		return "Touch ID is not available on this Mac"
	case -7:
		return "no fingerprint is enrolled in Touch ID"
	case -8:
		return "Touch ID is locked: unlock the Mac with its password first"
	}
	return fmt.Sprintf("Touch ID is not available (%d)", code)
}

func (t *touchID) Verify(reason string) error { return t.verify(reason) }

func (t *touchID) Has(id string) bool {
	ca := C.CString(id)
	defer C.free(unsafe.Pointer(ca))
	return C.yacm_kc_has(ca) != 0
}

func (t *touchID) Save(id string, key []byte) error {
	if len(key) == 0 {
		return errors.New("empty key")
	}
	ca := C.CString(id)
	defer C.free(unsafe.Pointer(ca))
	if s := C.yacm_kc_save(ca, unsafe.Pointer(&key[0]), C.int(len(key))); s != 0 {
		return fmt.Errorf("keychain: OSStatus %d", int(s))
	}
	return nil
}

func (t *touchID) Load(id string, reason string) ([]byte, error) {
	if !t.Has(id) {
		return nil, ErrNotSet
	}
	if err := t.verify(reason); err != nil {
		return nil, err
	}
	ca := C.CString(id)
	defer C.free(unsafe.Pointer(ca))
	var n, status C.int
	p := C.yacm_kc_load(ca, &n, &status)
	if p == nil {
		if status == -25300 { // errSecItemNotFound
			return nil, ErrNotSet
		}
		return nil, fmt.Errorf("keychain: OSStatus %d", int(status))
	}
	defer C.free(p)
	b := unsafe.Slice((*byte)(p), int(n))
	key := append([]byte(nil), b...)
	for i := range b {
		b[i] = 0
	}
	return key, nil
}

func (t *touchID) Delete(id string) error {
	ca := C.CString(id)
	defer C.free(unsafe.Pointer(ca))
	if s := C.yacm_kc_delete(ca); s != 0 {
		return fmt.Errorf("keychain: OSStatus %d", int(s))
	}
	return nil
}

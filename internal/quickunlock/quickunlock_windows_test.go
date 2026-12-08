// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package quickunlock

import (
	"strings"
	"testing"
)

// The interface ids as the Windows SDK has them: a wrong digit makes
// Windows answer E_NOINTERFACE (0x80004002).
func TestInterfaceIDs(t *testing.T) {
	for _, c := range []struct {
		name string
		got  string
		want string
	}{
		{"IUserConsentVerifierStatics", iidUserConsentVerifierStatics.String(), "AF4F3F91-564C-4DDC-B8B5-973447627C65"},
		{"IUserConsentVerifierInterop", iidUserConsentVerifierInterop.String(), "39E050C3-4E74-441A-8DC0-B81104DF949C"},
		{"IAsyncOperation<UserConsentVerificationResult>", iidAsyncVerification.String(), "FD596FFD-2318-558F-9DBE-D21DF43764A5"},
		{"IAsyncInfo", iidAsyncInfo.String(), "00000036-0000-0000-C000-000000000046"},
	} {
		if strings.Trim(c.got, "{}") != c.want {
			t.Errorf("%s: %s, want %s", c.name, c.got, c.want)
		}
	}
}

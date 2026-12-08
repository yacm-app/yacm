// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package core

import (
	"errors"
	"net/url"
	"os/exec"
	"runtime"
)

// openInBrowser opens an http or https address in the system browser. It
// does not use the Wails runtime, which drops addresses it does not like
// without a word; this one says why.
func openInBrowser(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("not a web address: " + raw)
	}
	s := u.String()
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		// No shell: the address is one argument of rundll32.
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", s)
	case "darwin":
		cmd = exec.Command("open", s)
	default:
		cmd = exec.Command("xdg-open", s)
	}
	if err := cmd.Start(); err != nil {
		return errors.New("could not start the browser: " + err.Error())
	}
	go cmd.Wait()
	return nil
}

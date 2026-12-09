// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package core

// Adding YACM to Claude Desktop (Settings > Integrations): the "yacm"
// entry under "mcpServers" in claude_desktop_config.json, written by YACM
// so nobody has to edit JSON by hand. Everything else in the file stays as
// it is, and the file before the change is kept as
// claude_desktop_config.json.bak.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

const claudeConfigName = "claude_desktop_config.json"

// claudeDirs are the folders Claude Desktop keeps its configuration in on
// this computer, those that exist (a variable for the tests). On Windows
// the app is an MSIX package and reads the copy in its package folder; the
// file in %APPDATA% is written too, as Edit Config opens that one.
var claudeDirs = func() []string {
	var dirs []string
	add := func(d string) {
		if st, err := os.Stat(d); err == nil && st.IsDir() {
			dirs = append(dirs, d)
		}
	}
	switch runtime.GOOS {
	case "windows":
		if local := os.Getenv("LOCALAPPDATA"); local != "" {
			pkgs, _ := filepath.Glob(filepath.Join(local, "Packages", "Claude_*", "LocalCache", "Roaming", "Claude"))
			for _, d := range pkgs {
				add(d)
			}
		}
		if roaming := os.Getenv("APPDATA"); roaming != "" {
			add(filepath.Join(roaming, "Claude"))
		}
	case "darwin":
		if home, err := os.UserHomeDir(); err == nil {
			add(filepath.Join(home, "Library", "Application Support", "Claude"))
		}
	default:
		if cfg, err := os.UserConfigDir(); err == nil {
			add(filepath.Join(cfg, "Claude"))
		}
	}
	return dirs
}

// ClaudeDesktop is whether YACM is in Claude Desktop's configuration.
type ClaudeDesktop struct {
	Found bool     `json:"found"` // Claude Desktop's folder is on this computer
	Files []string `json:"files"` // the configuration files YACM writes
	Added bool     `json:"added"` // every file has the entry YACM would write
	Other bool     `json:"other"` // a "yacm" entry with another command
	Error string   `json:"error"` // a file that is not valid JSON
}

type claudeServer struct {
	Command string   `json:"command"`
	Args    []string `json:"args"`
}

// readClaudeConfig reads the members of a configuration file (none if it
// does not exist yet).
func readClaudeConfig(path string) (map[string]json.RawMessage, map[string]json.RawMessage, error) {
	top, servers := map[string]json.RawMessage{}, map[string]json.RawMessage{}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) || (err == nil && len(bytes.TrimSpace(b)) == 0) {
		return top, servers, nil
	}
	if err != nil {
		return nil, nil, err
	}
	if err := json.Unmarshal(b, &top); err != nil || top == nil {
		return nil, nil, fmt.Errorf("%s is not valid JSON, so YACM leaves it alone: fix it or add the configuration by hand", path)
	}
	if raw, ok := top["mcpServers"]; ok && string(raw) != "null" {
		if err := json.Unmarshal(raw, &servers); err != nil || servers == nil {
			return nil, nil, fmt.Errorf(`"mcpServers" in %s is not a JSON object, so YACM leaves the file alone`, path)
		}
	}
	return top, servers, nil
}

// writeClaudeConfig writes the members back, keeping the old file as .bak.
func writeClaudeConfig(path string, top, servers map[string]json.RawMessage) error {
	raw, err := json.Marshal(servers)
	if err != nil {
		return err
	}
	top["mcpServers"] = raw
	b, err := json.MarshalIndent(top, "", "  ")
	if err != nil {
		return err
	}
	mode := os.FileMode(0o644)
	if old, err := os.ReadFile(path); err == nil {
		if st, err := os.Stat(path); err == nil {
			mode = st.Mode().Perm()
		}
		if err := os.WriteFile(path+".bak", old, mode); err != nil {
			return err
		}
	}
	tmp := path + ".yacm-tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), mode); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (a *App) yacmServer() claudeServer {
	info := a.AIConnectorInfo()
	return claudeServer{Command: info.Command, Args: info.Args}
}

// ClaudeDesktopStatus says whether YACM is in Claude Desktop's
// configuration on this computer.
func (a *App) ClaudeDesktopStatus() ClaudeDesktop {
	want := a.yacmServer()
	var st ClaudeDesktop
	dirs := claudeDirs()
	st.Found = len(dirs) > 0
	st.Added = st.Found
	for _, d := range dirs {
		p := filepath.Join(d, claudeConfigName)
		st.Files = append(st.Files, p)
		_, servers, err := readClaudeConfig(p)
		if err != nil {
			st.Error, st.Added = err.Error(), false
			continue
		}
		raw, ok := servers["yacm"]
		if !ok {
			st.Added = false
			continue
		}
		var got claudeServer
		if json.Unmarshal(raw, &got) != nil || got.Command != want.Command || fmt.Sprint(got.Args) != fmt.Sprint(want.Args) {
			st.Added, st.Other = false, true
		}
	}
	return st
}

// AddToClaudeDesktop writes the "yacm" entry into Claude Desktop's
// configuration (replacing an older one); other members stay as they are.
func (a *App) AddToClaudeDesktop() (ClaudeDesktop, error) {
	return a.changeClaudeDesktop(true)
}

// RemoveFromClaudeDesktop takes the "yacm" entry out again.
func (a *App) RemoveFromClaudeDesktop() (ClaudeDesktop, error) {
	return a.changeClaudeDesktop(false)
}

func (a *App) changeClaudeDesktop(add bool) (ClaudeDesktop, error) {
	dirs := claudeDirs()
	if len(dirs) == 0 {
		return a.ClaudeDesktopStatus(), errors.New("Claude Desktop is not installed for this user (no Claude folder found)")
	}
	entry, err := json.Marshal(a.yacmServer())
	if err != nil {
		return ClaudeDesktop{}, err
	}
	// Read every file first: nothing is written when one cannot be read.
	type file struct {
		path         string
		top, servers map[string]json.RawMessage
	}
	var files []file
	for _, d := range dirs {
		p := filepath.Join(d, claudeConfigName)
		top, servers, err := readClaudeConfig(p)
		if err != nil {
			return a.ClaudeDesktopStatus(), err
		}
		files = append(files, file{p, top, servers})
	}
	for _, f := range files {
		_, had := f.servers["yacm"]
		if !add && !had {
			continue
		}
		if add {
			f.servers["yacm"] = entry
		} else {
			delete(f.servers, "yacm")
		}
		if err := writeClaudeConfig(f.path, f.top, f.servers); err != nil {
			return a.ClaudeDesktopStatus(), err
		}
	}
	return a.ClaudeDesktopStatus(), nil
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package core

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/yacm-app/yacm/internal/mcp"
)

// mcpBridgeArg starts YACM as the AI connector's bridge: an assistant runs
// "yacm mcp" and talks MCP on its stdin and stdout; the bridge passes the
// tool calls to the running YACM over a local socket.
const mcpBridgeArg = "mcp"

// mcpBridge answers MCP itself and hands tool calls to the running YACM,
// connecting (again) when a call comes, so YACM may start later.
type mcpBridge struct {
	dir  string
	conn net.Conn
	sc   *bufio.Scanner
}

func runMCPBridge() int {
	loc, err := resolveDataDir()
	dir := loc.Default
	if dir == "" {
		dir = loc.Dir
	}
	if err != nil && dir == "" {
		os.Stderr.WriteString("yacm mcp: no data folder: " + err.Error() + "\n")
		return 1
	}
	b := &mcpBridge{dir: dir}
	defer b.close()
	err = mcp.Serve(context.Background(), os.Stdin, os.Stdout, mcp.Info{Name: "YACM", Version: appVersion, Instructions: mcpInstructions}, b)
	if err != nil {
		os.Stderr.WriteString("yacm mcp: " + err.Error() + "\n")
		return 1
	}
	return 0
}

func (b *mcpBridge) Tools() []mcp.Tool { return (&mcpTools{}).Tools() }

// The guide's documents, read by the bridge itself.
func (b *mcpBridge) Resources() []mcp.Resource { return helpResources() }

func (b *mcpBridge) ReadResource(uri string) (string, bool) { return readHelpResource(uri) }

func (b *mcpBridge) close() {
	if b.conn != nil {
		b.conn.Close()
		b.conn = nil
	}
}

var errNotRunning = errors.New("YACM is not running, or its AI connector is off. Start YACM and turn on Settings > AI > AI connector (MCP), then try again.")

func (b *mcpBridge) dial() error {
	token, err := os.ReadFile(filepath.Join(b.dir, mcpToken))
	if err != nil {
		return errNotRunning
	}
	c, err := net.DialTimeout("unix", filepath.Join(b.dir, mcpSocket), 3*time.Second)
	if err != nil {
		return errNotRunning
	}
	if _, err := c.Write([]byte(strings.TrimSpace(string(token)) + "\n")); err != nil {
		c.Close()
		return errNotRunning
	}
	b.conn = c
	b.sc = bufio.NewScanner(c)
	b.sc.Buffer(make([]byte, 64<<10), 8<<20)
	return nil
}

func (b *mcpBridge) Call(ctx context.Context, c mcp.Client, name string, args json.RawMessage) (string, bool) {
	if name == "yacm_help" {
		// Answered here, so it also helps when YACM is not running.
		return yacmHelp(args)
	}
	for try := 0; try < 2; try++ {
		if b.conn == nil {
			if err := b.dial(); err != nil {
				return err.Error(), true
			}
		}
		line, _ := json.Marshal(mcpCall{Client: c.Name, Tool: name, Args: args})
		if _, err := b.conn.Write(append(line, '\n')); err == nil && b.sc.Scan() {
			var res mcpResult
			if json.Unmarshal(b.sc.Bytes(), &res) == nil {
				return res.Text, res.IsError
			}
		}
		// YACM closed the connection (a wrong token after a restart, the
		// connector turned off): connect again once.
		b.close()
		if try == 0 && name != "list_sessions" && name != "open_session" {
			return "YACM was restarted or the connector was turned off; open the session again. " + errNotRunning.Error(), true
		}
	}
	return errNotRunning.Error(), true
}

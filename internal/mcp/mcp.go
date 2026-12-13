// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

// Package mcp is a Model Context Protocol server over a stream (stdio
// framing: one JSON-RPC message per line). It serves tools only. It speaks
// both eras: the stateless revision 2026-07-28 (per-request _meta and
// server/discover) and the earlier ones with the initialize handshake
// (2024-11-05 to 2025-11-25).
package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"sync"
)

// Versions the server speaks, newest first.
var (
	ModernVersions = []string{"2026-07-28"}
	LegacyVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}
)

// Tool is one tool the server offers.
type Tool struct {
	Name        string          `json:"name"`
	Title       string          `json:"title,omitempty"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
	Annotations *Annotations    `json:"annotations,omitempty"`
}

// Resource is a document the server offers to read (resources/list).
type Resource struct {
	URI         string `json:"uri"`
	Name        string `json:"name"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	MimeType    string `json:"mimeType,omitempty"`
}

// Resources is a Handler that also offers documents to read.
type Resources interface {
	Resources() []Resource
	ReadResource(uri string) (text string, ok bool)
}

// Annotations are hints about a tool for the client.
type Annotations struct {
	ReadOnly    bool `json:"readOnlyHint"`
	Destructive bool `json:"destructiveHint"`
	OpenWorld   bool `json:"openWorldHint"`
}

// Client is who is calling, as far as the client says.
type Client struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// Handler runs the tools.
type Handler interface {
	Tools() []Tool
	// Call runs a tool. The text goes back to the AI; isError marks a
	// failure the AI should see (a refused command, say).
	Call(ctx context.Context, client Client, name string, args json.RawMessage) (text string, isError bool)
}

// Info names the server.
type Info struct {
	Name, Version, Instructions string
}

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// JSON-RPC and MCP error codes.
const (
	codeParse       = -32700
	codeInvalid     = -32600
	codeNoMethod    = -32601
	codeParams      = -32602
	codeUnsupported = -32022 // UnsupportedProtocolVersionError (2026-07-28)
	codeNotFound    = -32002 // resource not found
)

const (
	metaVersion = "io.modelcontextprotocol/protocolVersion"
	metaClient  = "io.modelcontextprotocol/clientInfo"
	metaServer  = "io.modelcontextprotocol/serverInfo"
)

// Serve answers requests from r on w until r ends. Tool calls run one at a
// time, in order: YACM works with one session at a time.
func Serve(ctx context.Context, r io.Reader, w io.Writer, info Info, h Handler) error {
	s := &session{info: info, h: h, w: w}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 8<<20)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		if err := s.handle(ctx, line); err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return sc.Err()
}

type session struct {
	info   Info
	h      Handler
	w      io.Writer
	wmu    sync.Mutex
	legacy string // the version agreed by initialize
	client Client
}

func (s *session) send(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	_, err = s.w.Write(append(b, '\n'))
	return err
}

func (s *session) reply(id json.RawMessage, result any) error {
	return s.send(response{JSONRPC: "2.0", ID: id, Result: result})
}

func (s *session) fail(id json.RawMessage, code int, msg string, data any) error {
	if id == nil {
		id = json.RawMessage("null")
	}
	return s.send(response{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: code, Message: msg, Data: data}})
}

func allVersions() []string { return append(slices.Clone(ModernVersions), LegacyVersions...) }

func (s *session) handle(ctx context.Context, line []byte) error {
	var req request
	if err := json.Unmarshal(line, &req); err != nil {
		return s.fail(nil, codeParse, "parse error", nil)
	}
	if req.JSONRPC != "2.0" || req.Method == "" {
		if req.ID == nil {
			return nil // a response or junk: nothing to answer
		}
		return s.fail(req.ID, codeInvalid, "invalid request", nil)
	}
	if req.ID == nil {
		return nil // notifications (initialized, cancelled…) need no answer
	}
	var p struct {
		Meta            map[string]json.RawMessage `json:"_meta"`
		ProtocolVersion string                     `json:"protocolVersion"`
		ClientInfo      Client                     `json:"clientInfo"`
		Name            string                     `json:"name"`
		Arguments       json.RawMessage            `json:"arguments"`
		URI             string                     `json:"uri"`
	}
	if len(req.Params) > 0 {
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return s.fail(req.ID, codeParams, "invalid params", nil)
		}
	}

	if req.Method == "initialize" {
		v := p.ProtocolVersion
		if !slices.Contains(LegacyVersions, v) {
			v = LegacyVersions[0]
		}
		s.legacy, s.client = v, p.ClientInfo
		return s.reply(req.ID, map[string]any{
			"protocolVersion": v,
			"capabilities":    s.capabilities(),
			"serverInfo":      map[string]string{"name": s.info.Name, "version": s.info.Version},
			"instructions":    s.info.Instructions,
		})
	}

	// The era of this request: modern requests carry their version.
	modern := false
	if raw, ok := p.Meta[metaVersion]; ok {
		var v string
		_ = json.Unmarshal(raw, &v)
		if !slices.Contains(allVersions(), v) {
			return s.fail(req.ID, codeUnsupported, "Unsupported protocol version", map[string]any{"supported": allVersions(), "requested": v})
		}
		modern = slices.Contains(ModernVersions, v)
		if raw, ok := p.Meta[metaClient]; ok {
			_ = json.Unmarshal(raw, &s.client)
		}
	}
	if req.Method == "ping" {
		return s.reply(req.ID, map[string]any{})
	}
	if req.Method == "server/discover" {
		return s.reply(req.ID, cacheHints(map[string]any{
			"resultType":        "complete",
			"supportedVersions": allVersions(),
			"capabilities":      s.capabilities(),
			"_meta":             map[string]any{metaServer: map[string]string{"name": s.info.Name, "version": s.info.Version}},
			"instructions":      s.info.Instructions,
		}))
	}
	if !modern && s.legacy == "" {
		return s.fail(req.ID, codeInvalid, "send initialize first, or the protocol version in _meta", map[string]any{"supported": allVersions()})
	}
	result := func(m map[string]any) map[string]any {
		if modern {
			m["resultType"] = "complete"
		}
		return m
	}
	switch req.Method {
	case "tools/list":
		m := result(map[string]any{"tools": s.h.Tools()})
		if modern {
			m = cacheHints(m)
		}
		return s.reply(req.ID, m)
	case "tools/call":
		known := false
		for _, t := range s.h.Tools() {
			known = known || t.Name == p.Name
		}
		if !known {
			return s.fail(req.ID, codeParams, fmt.Sprintf("unknown tool %q", p.Name), nil)
		}
		text, isErr := s.h.Call(ctx, s.client, p.Name, p.Arguments)
		return s.reply(req.ID, result(map[string]any{
			"content": []map[string]string{{"type": "text", "text": text}},
			"isError": isErr,
		}))
	case "resources/list":
		list := []Resource{}
		if rh, ok := s.h.(Resources); ok {
			list = append(list, rh.Resources()...)
		}
		m := result(map[string]any{"resources": list})
		if modern {
			m = cacheHints(m)
		}
		return s.reply(req.ID, m)
	case "resources/read":
		rh, ok := s.h.(Resources)
		var text string
		if ok {
			text, ok = rh.ReadResource(p.URI)
		}
		if !ok {
			return s.fail(req.ID, codeNotFound, "Resource not found", map[string]any{"uri": p.URI})
		}
		mime := "text/plain"
		for _, r := range rh.Resources() {
			if r.URI == p.URI && r.MimeType != "" {
				mime = r.MimeType
			}
		}
		m := result(map[string]any{"contents": []map[string]string{{"uri": p.URI, "mimeType": mime, "text": text}}})
		if modern {
			m = cacheHints(m)
		}
		return s.reply(req.ID, m)
	case "resources/templates/list", "prompts/list":
		key := "resourceTemplates"
		if req.Method == "prompts/list" {
			key = "prompts"
		}
		m := result(map[string]any{key: []any{}})
		if modern {
			m = cacheHints(m)
		}
		return s.reply(req.ID, m)
	}
	return s.fail(req.ID, codeNoMethod, "method not found: "+req.Method, nil)
}

// capabilities are what the server offers: tools, and resources when the
// handler has documents.
func (s *session) capabilities() map[string]any {
	c := map[string]any{"tools": map[string]any{}}
	if _, ok := s.h.(Resources); ok {
		c["resources"] = map[string]any{}
	}
	return c
}

// cacheHints adds the caching fields that 2026-07-28 requires on complete
// results of server/discover and the list methods: clients such as Codex
// refuse a discover result without them. ttlMs 0: always fetch again (the
// tools depend on the running YACM); private: not for shared caches.
func cacheHints(m map[string]any) map[string]any {
	m["ttlMs"] = 0
	m["cacheScope"] = "private"
	return m
}

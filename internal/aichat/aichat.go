// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

// Package aichat talks to a chat model with tools, streaming the answer:
// the Anthropic Messages API, and the OpenAI chat completions API that
// OpenAI and many others speak (Azure OpenAI, GitHub Models, Ollama, LM
// Studio, OpenRouter). The user brings the API key; nothing here keeps
// state between calls.
package aichat

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
)

// Provider kinds.
const (
	Anthropic = "anthropic"
	OpenAI    = "openai"
	// Compatible is any server speaking the OpenAI chat completions API at
	// a URL the user gives.
	Compatible = "compatible"
)

// Block is one part of a message.
type Block struct {
	Type    string          `json:"type"` // text, tool_use, tool_result
	Text    string          `json:"text,omitempty"`
	ID      string          `json:"id,omitempty"` // tool_use id, or the id a tool_result answers
	Name    string          `json:"name,omitempty"`
	Input   json.RawMessage `json:"input,omitempty"`
	IsError bool            `json:"isError,omitempty"`
}

// Message is one turn: "user" (text or tool results) or "assistant".
type Message struct {
	Role    string  `json:"role"`
	Content []Block `json:"content"`
}

// Tool is a function the model may call.
type Tool struct {
	Name        string
	Description string
	Schema      json.RawMessage
}

// Request is one call to the model.
type Request struct {
	Model     string
	System    string
	Messages  []Message
	Tools     []Tool
	MaxTokens int
}

// Config chooses the provider.
type Config struct {
	Kind string
	URL  string // base URL with its version path; empty: the provider's own
	Key  string
}

// Client calls one provider.
type Client struct {
	cfg Config
	hc  *http.Client
}

// New returns a client; hc nil means http.DefaultClient.
func New(cfg Config, hc *http.Client) (*Client, error) {
	if hc == nil {
		hc = http.DefaultClient
	}
	switch cfg.Kind {
	case Anthropic:
		if cfg.URL == "" {
			cfg.URL = "https://api.anthropic.com/v1"
		}
	case OpenAI:
		if cfg.URL == "" {
			cfg.URL = "https://api.openai.com/v1"
		}
	case Compatible:
		if cfg.URL == "" {
			return nil, errors.New("enter the address of the server (for example http://localhost:11434/v1)")
		}
	default:
		return nil, fmt.Errorf("unknown AI provider %q", cfg.Kind)
	}
	cfg.URL = strings.TrimRight(cfg.URL, "/")
	return &Client{cfg: cfg, hc: hc}, nil
}

func (c *Client) do(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		r = strings.NewReader(string(b))
	}
	req, err := http.NewRequestWithContext(ctx, method, c.cfg.URL+path, r)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.cfg.Kind == Anthropic {
		req.Header.Set("x-api-key", c.cfg.Key)
		req.Header.Set("anthropic-version", "2023-06-01")
	} else if c.cfg.Key != "" {
		req.Header.Set("Authorization", "Bearer "+c.cfg.Key)
		if c.cfg.Kind == Compatible {
			req.Header.Set("api-key", c.cfg.Key) // Azure OpenAI
		}
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, apiError(resp.StatusCode, b)
	}
	return resp, nil
}

// apiError turns an error answer into a short message.
func apiError(status int, b []byte) error {
	var e struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
		Message string `json:"message"`
	}
	msg := strings.TrimSpace(string(b))
	if json.Unmarshal(b, &e) == nil {
		if e.Error.Message != "" {
			msg = e.Error.Message
		} else if e.Message != "" {
			msg = e.Message
		}
	}
	switch status {
	case 401, 403:
		return fmt.Errorf("the provider refused the API key (%d): %s", status, msg)
	case 429:
		return fmt.Errorf("the provider's rate or spending limit was reached: %s", msg)
	}
	return fmt.Errorf("the provider answered %d: %s", status, msg)
}

// Models lists the model names the key may use.
func (c *Client) Models(ctx context.Context) ([]string, error) {
	resp, err := c.do(ctx, "GET", "/models", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var l struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
		Models []struct { // Ollama's own list
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&l); err != nil {
		return nil, err
	}
	var out []string
	for _, m := range l.Data {
		out = append(out, m.ID)
	}
	for _, m := range l.Models {
		out = append(out, m.Name)
	}
	if c.cfg.Kind != Anthropic { // Anthropic lists the newest first
		sort.Strings(out)
	}
	return out, nil
}

// Send calls the model once and streams its text to onText. It returns the
// whole answer and why the model stopped ("tool_use" when it called tools).
func (c *Client) Send(ctx context.Context, r Request, onText func(string)) (Message, string, error) {
	if r.MaxTokens <= 0 {
		r.MaxTokens = 8192
	}
	if c.cfg.Kind == Anthropic {
		return c.sendAnthropic(ctx, r, onText)
	}
	return c.sendOpenAI(ctx, r, onText)
}

// sse reads server-sent events: f gets each event's name and data.
func sse(body io.Reader, f func(event, data string) error) error {
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	event, data := "", []string{}
	flush := func() error {
		if len(data) == 0 {
			event = ""
			return nil
		}
		err := f(event, strings.Join(data, "\n"))
		event, data = "", data[:0]
		return err
	}
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			if err := flush(); err != nil {
				return err
			}
		case strings.HasPrefix(line, "event:"):
			event = strings.TrimSpace(line[6:])
		case strings.HasPrefix(line, "data:"):
			data = append(data, strings.TrimPrefix(line[5:], " "))
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return flush()
}

var errDone = errors.New("done")

// ---- Anthropic ----

func (c *Client) sendAnthropic(ctx context.Context, r Request, onText func(string)) (Message, string, error) {
	type tool struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		InputSchema json.RawMessage `json:"input_schema"`
	}
	type block struct {
		Type      string          `json:"type"`
		Text      string          `json:"text,omitempty"`
		ID        string          `json:"id,omitempty"`
		Name      string          `json:"name,omitempty"`
		Input     json.RawMessage `json:"input,omitempty"`
		ToolUseID string          `json:"tool_use_id,omitempty"`
		Content   string          `json:"content,omitempty"`
		IsError   bool            `json:"is_error,omitempty"`
	}
	type msg struct {
		Role    string  `json:"role"`
		Content []block `json:"content"`
	}
	body := struct {
		Model     string `json:"model"`
		MaxTokens int    `json:"max_tokens"`
		System    string `json:"system,omitempty"`
		Messages  []msg  `json:"messages"`
		Tools     []tool `json:"tools,omitempty"`
		Stream    bool   `json:"stream"`
	}{Model: r.Model, MaxTokens: r.MaxTokens, System: r.System, Stream: true}
	for _, t := range r.Tools {
		body.Tools = append(body.Tools, tool{t.Name, t.Description, t.Schema})
	}
	for _, m := range r.Messages {
		om := msg{Role: m.Role}
		for _, b := range m.Content {
			switch b.Type {
			case "text":
				if b.Text != "" {
					om.Content = append(om.Content, block{Type: "text", Text: b.Text})
				}
			case "tool_use":
				in := b.Input
				if len(in) == 0 {
					in = json.RawMessage("{}")
				}
				om.Content = append(om.Content, block{Type: "tool_use", ID: b.ID, Name: b.Name, Input: in})
			case "tool_result":
				om.Content = append(om.Content, block{Type: "tool_result", ToolUseID: b.ID, Content: b.Text, IsError: b.IsError})
			}
		}
		if len(om.Content) > 0 {
			body.Messages = append(body.Messages, om)
		}
	}
	resp, err := c.do(ctx, "POST", "/messages", body)
	if err != nil {
		return Message{}, "", err
	}
	defer resp.Body.Close()

	out := Message{Role: "assistant"}
	var parts []*Block
	var inputs []*strings.Builder
	stop := ""
	err = sse(resp.Body, func(event, data string) error {
		var ev struct {
			Type         string `json:"type"`
			Index        int    `json:"index"`
			ContentBlock struct {
				Type string `json:"type"`
				ID   string `json:"id"`
				Name string `json:"name"`
				Text string `json:"text"`
			} `json:"content_block"`
			Delta struct {
				Type        string `json:"type"`
				Text        string `json:"text"`
				PartialJSON string `json:"partial_json"`
				StopReason  string `json:"stop_reason"`
			} `json:"delta"`
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal([]byte(data), &ev) != nil {
			return nil
		}
		switch ev.Type {
		case "content_block_start":
			for len(parts) <= ev.Index {
				parts = append(parts, nil)
				inputs = append(inputs, &strings.Builder{})
			}
			b := &Block{Type: ev.ContentBlock.Type, ID: ev.ContentBlock.ID, Name: ev.ContentBlock.Name, Text: ev.ContentBlock.Text}
			parts[ev.Index] = b
			if b.Type == "text" && b.Text != "" {
				onText(b.Text)
			}
		case "content_block_delta":
			if ev.Index >= len(parts) || parts[ev.Index] == nil {
				return nil
			}
			switch ev.Delta.Type {
			case "text_delta":
				parts[ev.Index].Text += ev.Delta.Text
				onText(ev.Delta.Text)
			case "input_json_delta":
				inputs[ev.Index].WriteString(ev.Delta.PartialJSON)
			}
		case "message_delta":
			if ev.Delta.StopReason != "" {
				stop = ev.Delta.StopReason
			}
		case "message_stop":
			return errDone
		case "error":
			return errors.New("the provider stopped: " + ev.Error.Message)
		}
		return nil
	})
	if err != nil && err != errDone {
		return Message{}, "", err
	}
	for i, b := range parts {
		if b == nil || (b.Type != "text" && b.Type != "tool_use") {
			continue // thinking and other blocks stay out
		}
		if b.Type == "tool_use" {
			b.Input = json.RawMessage(inputs[i].String())
			if len(b.Input) == 0 {
				b.Input = json.RawMessage("{}")
			}
		}
		out.Content = append(out.Content, *b)
	}
	return out, stop, nil
}

// ---- OpenAI chat completions ----

func (c *Client) sendOpenAI(ctx context.Context, r Request, onText func(string)) (Message, string, error) {
	type fn struct {
		Name        string          `json:"name"`
		Description string          `json:"description,omitempty"`
		Parameters  json.RawMessage `json:"parameters,omitempty"`
		Arguments   *string         `json:"arguments,omitempty"`
	}
	type call struct {
		ID       string `json:"id"`
		Type     string `json:"type"`
		Function fn     `json:"function"`
	}
	type msg struct {
		Role       string  `json:"role"`
		Content    *string `json:"content"`
		ToolCalls  []call  `json:"tool_calls,omitempty"`
		ToolCallID string  `json:"tool_call_id,omitempty"`
	}
	type tool struct {
		Type     string `json:"type"`
		Function fn     `json:"function"`
	}
	str := func(s string) *string { return &s }
	body := struct {
		Model    string `json:"model"`
		Messages []msg  `json:"messages"`
		Tools    []tool `json:"tools,omitempty"`
		Stream   bool   `json:"stream"`
	}{Model: r.Model, Stream: true}
	if r.System != "" {
		body.Messages = append(body.Messages, msg{Role: "system", Content: str(r.System)})
	}
	for _, t := range r.Tools {
		body.Tools = append(body.Tools, tool{Type: "function", Function: fn{Name: t.Name, Description: t.Description, Parameters: t.Schema}})
	}
	for _, m := range r.Messages {
		var text []string
		var calls []call
		for _, b := range m.Content {
			switch b.Type {
			case "text":
				text = append(text, b.Text)
			case "tool_use":
				args := string(b.Input)
				if args == "" {
					args = "{}"
				}
				calls = append(calls, call{ID: b.ID, Type: "function", Function: fn{Name: b.Name, Arguments: &args}})
			case "tool_result":
				body.Messages = append(body.Messages, msg{Role: "tool", ToolCallID: b.ID, Content: str(b.Text)})
			}
		}
		if len(text) > 0 || len(calls) > 0 {
			om := msg{Role: m.Role, ToolCalls: calls}
			if len(text) > 0 {
				om.Content = str(strings.Join(text, "\n"))
			}
			body.Messages = append(body.Messages, om)
		}
	}
	resp, err := c.do(ctx, "POST", "/chat/completions", body)
	if err != nil {
		return Message{}, "", err
	}
	defer resp.Body.Close()

	var text strings.Builder
	type pending struct {
		id, name string
		args     strings.Builder
	}
	var calls []*pending
	stop := ""
	err = sse(resp.Body, func(_, data string) error {
		if strings.TrimSpace(data) == "[DONE]" {
			return errDone
		}
		var ch struct {
			Choices []struct {
				Delta struct {
					Content   string `json:"content"`
					ToolCalls []struct {
						Index    int    `json:"index"`
						ID       string `json:"id"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
				FinishReason string `json:"finish_reason"`
			} `json:"choices"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal([]byte(data), &ch) != nil {
			return nil
		}
		if ch.Error != nil {
			return errors.New("the provider stopped: " + ch.Error.Message)
		}
		for _, c := range ch.Choices {
			if c.Delta.Content != "" {
				text.WriteString(c.Delta.Content)
				onText(c.Delta.Content)
			}
			for _, tc := range c.Delta.ToolCalls {
				for len(calls) <= tc.Index {
					calls = append(calls, &pending{})
				}
				p := calls[tc.Index]
				if tc.ID != "" {
					p.id = tc.ID
				}
				if tc.Function.Name != "" {
					p.name = tc.Function.Name
				}
				p.args.WriteString(tc.Function.Arguments)
			}
			if c.FinishReason != "" {
				stop = c.FinishReason
			}
		}
		return nil
	})
	if err != nil && err != errDone {
		return Message{}, "", err
	}
	out := Message{Role: "assistant"}
	if text.Len() > 0 {
		out.Content = append(out.Content, Block{Type: "text", Text: text.String()})
	}
	for i, p := range calls {
		if p.name == "" {
			continue
		}
		id := p.id
		if id == "" {
			id = fmt.Sprintf("call_%d", i)
		}
		args := p.args.String()
		if strings.TrimSpace(args) == "" {
			args = "{}"
		}
		out.Content = append(out.Content, Block{Type: "tool_use", ID: id, Name: p.name, Input: json.RawMessage(args)})
	}
	if stop == "tool_calls" || (stop == "" && len(calls) > 0) {
		stop = "tool_use"
	}
	return out, stop, nil
}

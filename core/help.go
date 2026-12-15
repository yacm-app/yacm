// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package core

// yacm_help: AI assistants and the AI chat search YACM's own user guide,
// built into the program, to answer questions about YACM itself. The
// bridge answers it without the running YACM, and offers the documents as
// MCP resources too.

import (
	"encoding/json"
	"io/fs"
	"strings"
	"sync"

	"github.com/yacm-app/yacm/internal/helpdocs"
	"github.com/yacm-app/yacm/internal/mcp"
)

var help struct {
	sync.Mutex
	fsys fs.FS
	idx  *helpdocs.Index
	err  error
}

// setHelpDocs sets the guide's files (Config.Docs); they are read when
// first asked for.
func setHelpDocs(fsys fs.FS) {
	help.Lock()
	defer help.Unlock()
	help.fsys, help.idx, help.err = fsys, nil, nil
}

func helpIndex() (*helpdocs.Index, error) {
	help.Lock()
	defer help.Unlock()
	if help.idx == nil && help.err == nil {
		if help.fsys == nil {
			help.err = fs.ErrNotExist
		} else {
			help.idx, help.err = helpdocs.Load(help.fsys)
		}
	}
	return help.idx, help.err
}

const yacmHelpDescription = "Searches YACM's own user guide (this version) and returns the parts that answer a question about YACM: how to set something up, where an option is, what a message means, why something does not work. Ask with question, or read a whole section with section (the answer lists them). Use it before guessing about YACM; it does not touch any session."

var yacmHelpTool = mcp.Tool{Name: "yacm_help", Title: "Search the YACM guide",
	Description: yacmHelpDescription,
	InputSchema: schema(`"question":{"type":"string","description":"The question or a few words about it"},"section":{"type":"string","description":"A section of the guide to read whole, by its heading"}`),
	Annotations: &mcp.Annotations{ReadOnly: true}}

// helpMax is about how much of the guide one answer gives: enough to
// answer, small enough for the model's context.
const (
	helpMax        = 6000
	helpSectionMax = 12000
)

// yacmHelp answers the tool's arguments.
func yacmHelp(args json.RawMessage) (string, bool) {
	var p struct {
		Question string `json:"question"`
		Section  string `json:"section"`
	}
	if len(args) > 0 {
		if err := json.Unmarshal(args, &p); err != nil {
			return "invalid arguments: " + err.Error(), true
		}
	}
	x, err := helpIndex()
	if err != nil {
		return "This build of YACM has no user guide built in; see https://github.com/yacm-app/yacm/blob/main/docs/guide.md.", true
	}
	if strings.TrimSpace(p.Question) == "" && strings.TrimSpace(p.Section) == "" {
		return "Ask with question, or give a section to read. The guide's sections:\n\n" + x.Contents(), false
	}
	max := helpMax
	if p.Section != "" {
		max = helpSectionMax
	}
	return x.Answer(p.Question, p.Section, max)
}

const helpURI = "yacm://docs/"

// helpResources are the guide's documents as MCP resources.
func helpResources() []mcp.Resource {
	x, err := helpIndex()
	if err != nil {
		return nil
	}
	var out []mcp.Resource
	for _, d := range x.Docs() {
		out = append(out, mcp.Resource{URI: helpURI + d.Name, Name: d.Name, Title: d.Title,
			Description: d.Title + " for YACM " + appVersion, MimeType: "text/markdown"})
	}
	return out
}

func readHelpResource(uri string) (string, bool) {
	x, err := helpIndex()
	if err != nil || !strings.HasPrefix(uri, helpURI) {
		return "", false
	}
	for _, d := range x.Docs() {
		if d.Name == strings.TrimPrefix(uri, helpURI) {
			return d.Text, true
		}
	}
	return "", false
}

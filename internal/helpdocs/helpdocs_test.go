// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package helpdocs

import (
	"os"
	"strings"
	"testing"
	"testing/fstest"
)

const guide = `# Test guide

Intro text.

## Connections

- **Jump hosts**: a session can go through one or more jump hosts,
  set in Edit > Connection > Jump hosts.
- **Serial**: on Linux the user needs to be in the dialout group to
  open /dev/ttyUSB0.

A paragraph after the list about keepalive.

## Logins

Credential profiles keep a user and password in the vault.

### Windows Hello

The vault opens with Windows Hello after setting it up in Settings > Security.

` + "```" + `
# not a heading
` + "```" + `
`

func TestSearchAndSections(t *testing.T) {
	x, err := Load(fstest.MapFS{"guide.md": {Data: []byte(guide)}, "other.txt": {Data: []byte("no")}})
	if err != nil {
		t.Fatal(err)
	}
	if len(x.Docs()) != 1 || x.Docs()[0].Title != "Test guide" {
		t.Fatalf("docs %+v", x.Docs())
	}
	var titles []string
	for _, s := range x.Sections() {
		titles = append(titles, s.Title())
	}
	if got := strings.Join(titles, " | "); got != "Test guide | Test guide > Connections | Test guide > Logins | Test guide > Logins > Windows Hello" {
		t.Fatalf("sections: %s", got)
	}
	hits := x.Search("serial port permission denied on linux ttyUSB0", 3)
	if len(hits) == 0 || hits[0].Name != "Serial" {
		t.Fatalf("serial: %+v", hits)
	}
	if hits := x.Search("How do I connect through a jump host?", 3); len(hits) == 0 || hits[0].Name != "Jump hosts" {
		t.Fatalf("jump: %+v", hits)
	}
	// A paragraph after a list is a part of its own.
	if hits := x.Search("keepalive", 3); len(hits) != 1 || !strings.HasPrefix(hits[0].Text, "A paragraph after") {
		t.Fatalf("paragraph: %+v", hits)
	}
	if hits := x.Search("the and how", 3); hits != nil {
		t.Fatalf("stop words: %+v", hits)
	}
	// A section with its subsections; a code line is not a heading.
	text, isErr := x.Answer("", "logins", 10000)
	if isErr || !strings.Contains(text, "# Test guide > Logins") || !strings.Contains(text, "### Windows Hello") || !strings.Contains(text, "# not a heading") {
		t.Fatalf("section: %v %s", isErr, text)
	}
	if text, isErr := x.Answer("", "nothing like it", 1000); !isErr || !strings.Contains(text, "Test guide: Connections; Logins; Logins > Windows Hello") {
		t.Fatalf("missing section: %s", text)
	}
	text, _ = x.Answer("windows hello vault", "", 10000)
	if !strings.HasPrefix(text, "## Test guide > Logins > Windows Hello") || !strings.Contains(text, "Ask for a whole section") {
		t.Fatalf("answer: %s", text)
	}
}

// The real guide: common questions find the right place.
func TestRealGuide(t *testing.T) {
	// The documents main.go builds in.
	fsys := fstest.MapFS{}
	for _, n := range []string{"guide.md", "import-export.md", "security-compliance.md"} {
		b, err := os.ReadFile("../../docs/" + n)
		if err != nil {
			t.Skip(err)
		}
		fsys[n] = &fstest.MapFile{Data: b}
	}
	x, err := Load(fsys)
	if err != nil {
		t.Fatal(err)
	}
	for q, want := range map[string]string{
		"How do I set up a jump host?":            "jump",
		"Codex does not see the YACM tools":       "AI",
		"serial port on Linux permission denied":  "erial",
		"team library publish changes conflict":   "Team libraries",
		"import sessions from SecureCRT":          "mport",
		"Windows Hello unlock the vault":          "Hello",
		"where is my data folder, can I move it":  "data",
		"TFTP server copy firmware to the switch": "ile",
	} {
		hits := x.Search(q, 3)
		if len(hits) == 0 {
			t.Errorf("%q: nothing", q)
			continue
		}
		found := false
		for _, h := range hits {
			found = found || strings.Contains(h.Section.Title()+" "+h.Name+" "+h.Text, want)
		}
		if !found {
			t.Errorf("%q: %s / %s", q, hits[0].Section.Title(), hits[0].Name)
		}
	}
}

func TestTablesAndContents(t *testing.T) {
	x := New([]Doc{{Name: "imp", Text: "# Import\n\n- [Programs](#programs)\n- [Lists](#lists)\n\n## Programs\n\n| Program | Passwords |\n|---|---|\n| **SecureCRT** (all) | Encrypted ones |\n| **PuTTY** | None |\n"}})
	hits := x.Search("putty passwords", 5)
	if len(hits) != 2 || hits[0].Name != "PuTTY" || !strings.HasPrefix(hits[0].Text, "| Program | Passwords |\n|---|---|\n| **PuTTY**") {
		t.Fatalf("table: %+v", hits)
	}
	if hits := x.Search("lists", 5); len(hits) != 0 {
		t.Fatalf("contents searched: %+v", hits)
	}
}

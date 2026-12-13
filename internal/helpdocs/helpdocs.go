// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

// Package helpdocs answers questions about YACM from its own guide: the
// Markdown documents built into the program, cut into sections (by
// heading) and parts (paragraphs and list items), searched by word.
package helpdocs

import (
	"fmt"
	"io/fs"
	"math"
	"path"
	"regexp"
	"sort"
	"strings"
	"unicode"
)

// Doc is one document of the guide.
type Doc struct {
	Name  string // file name without .md: "guide"
	Title string // its first heading
	Text  string
}

// Section is the text under one heading, with the headings above it.
type Section struct {
	Doc   string
	Path  []string // headings from the document's title down
	Text  string   // the section's own text, without its subsections
	parts []part
}

// Title is the section's place: "YACM user guide > Logins".
func (s Section) Title() string { return strings.Join(s.Path, " > ") }

type part struct {
	name  string // the bold name a list item starts with, if any
	text  string
	words map[string]int
	size  int             // number of words, for weighing long parts down
	head  map[string]bool // words of the headings above it
	named map[string]bool // words of its bold name
}

// Index is the searchable guide.
type Index struct {
	docs     []Doc
	sections []Section
	df       map[string]int
	parts    int
	avg      float64 // average part size
}

// Load reads every .md file at the top of fsys.
func Load(fsys fs.FS) (*Index, error) {
	names, err := fs.Glob(fsys, "*.md")
	if err != nil {
		return nil, err
	}
	sort.Strings(names)
	var docs []Doc
	for _, n := range names {
		b, err := fs.ReadFile(fsys, n)
		if err != nil {
			return nil, err
		}
		docs = append(docs, Doc{Name: strings.TrimSuffix(path.Base(n), ".md"), Text: string(b)})
	}
	if len(docs) == 0 {
		return nil, fmt.Errorf("no documents")
	}
	return New(docs), nil
}

// New indexes the documents.
func New(docs []Doc) *Index {
	x := &Index{df: map[string]int{}}
	for _, d := range docs {
		secs := split(d)
		if len(secs) > 0 && len(secs[0].Path) > 0 {
			d.Title = secs[0].Path[0]
		}
		x.docs = append(x.docs, d)
		for _, s := range secs {
			for _, p := range s.parts {
				x.parts++
				x.avg += float64(p.size)
				for w := range p.words {
					x.df[w]++
				}
			}
			x.sections = append(x.sections, s)
		}
	}
	if x.parts > 0 {
		x.avg /= float64(x.parts)
	}
	return x
}

// Docs are the documents, for listing them.
func (x *Index) Docs() []Doc { return x.docs }

// Sections are every section, in the order of the documents.
func (x *Index) Sections() []Section { return x.sections }

// split cuts a document at its headings and each section into parts.
func split(d Doc) []Section {
	var out []Section
	var heads []string
	var body []string
	inCode := false
	flush := func() {
		if len(heads) == 0 && strings.TrimSpace(strings.Join(body, "\n")) == "" {
			body = nil
			return
		}
		p := append([]string(nil), heads...)
		if len(p) == 0 {
			p = []string{d.Name}
		}
		s := Section{Doc: d.Name, Path: p, Text: strings.TrimSpace(strings.Join(body, "\n"))}
		s.parts = parts(s)
		out = append(out, s)
		body = nil
	}
	for _, line := range strings.Split(strings.ReplaceAll(d.Text, "\r\n", "\n"), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			inCode = !inCode
		}
		if !inCode && strings.HasPrefix(line, "#") {
			level := len(line) - len(strings.TrimLeft(line, "#"))
			title := strings.TrimSpace(line[level:])
			if level > 0 && level <= 4 && title != "" {
				flush()
				if level-1 < len(heads) {
					heads = heads[:level-1]
				}
				for len(heads) < level-1 {
					heads = append(heads, "")
				}
				heads = append(heads, title)
				continue
			}
		}
		body = append(body, line)
	}
	flush()
	// Drop empty levels a document may skip (# then ###).
	for i := range out {
		var p []string
		for _, h := range out[i].Path {
			if h != "" {
				p = append(p, h)
			}
		}
		out[i].Path = p
	}
	return out
}

// parts cuts a section into paragraphs and top-level list items.
func parts(s Section) []part {
	var out []part
	var cur []string
	one := func(t, name string) {
		p := part{text: t, name: name, words: map[string]int{}, head: map[string]bool{}, named: map[string]bool{}}
		for _, w := range words(t) {
			p.words[w]++
			p.size++
		}
		for _, w := range words(strings.Join(s.Path, " ")) {
			p.head[w] = true
		}
		for _, w := range words(p.name) {
			p.named[w] = true
		}
		out = append(out, p)
	}
	add := func() {
		t := strings.TrimSpace(strings.Join(cur, "\n"))
		cur = nil
		switch {
		case t == "" || toc.MatchString(t):
			// A table of contents only repeats the headings.
		case isTable(t):
			// Each row of a table is a part, under the table's header.
			rows := strings.Split(t, "\n")
			for _, r := range rows[2:] {
				name := strings.TrimSpace(strings.SplitN(strings.Trim(r, "| "), "|", 2)[0])
				one(rows[0]+"\n"+rows[1]+"\n"+r, boldName(name))
			}
		default:
			name := ""
			if strings.HasPrefix(t, "- ") {
				name = boldName(t[2:])
			}
			one(t, name)
		}
	}
	inCode, prevBlank := false, false
	for _, line := range strings.Split(s.Text, "\n") {
		blank := strings.TrimSpace(line) == ""
		fence := strings.HasPrefix(strings.TrimSpace(line), "```")
		if !inCode {
			switch {
			case strings.HasPrefix(line, "- ") || strings.HasPrefix(line, "* ") || isNumbered(line):
				add() // a list item starts a part
			case !blank && prevBlank && line[0] != ' ' && line[0] != '\t':
				add() // so does a paragraph after a blank line
			}
		}
		if fence {
			inCode = !inCode
		}
		prevBlank = blank
		if blank && len(cur) == 0 {
			continue
		}
		cur = append(cur, line)
	}
	add()
	return out
}

var toc = regexp.MustCompile(`^[-*] \[[^\]]*\]\(#[^)]*\)$`)

// isTable says whether a part is a Markdown table with rows.
func isTable(t string) bool {
	rows := strings.Split(t, "\n")
	if len(rows) < 3 || !strings.HasPrefix(rows[1], "|") || strings.Trim(rows[1], "|-: ") != "" {
		return false
	}
	for _, r := range rows {
		if !strings.HasPrefix(r, "|") {
			return false
		}
	}
	return true
}

// boldName is the bold text a list item or table cell starts with.
func boldName(t string) string {
	if !strings.HasPrefix(t, "**") {
		return ""
	}
	if i := strings.Index(t[2:], "**"); i > 0 {
		return t[2 : 2+i]
	}
	return ""
}

func isNumbered(line string) bool {
	i := 0
	for i < len(line) && line[i] >= '0' && line[i] <= '9' {
		i++
	}
	return i > 0 && i+1 < len(line) && (line[i] == '.' || line[i] == ')') && line[i+1] == ' '
}

// stop are words that say nothing about the subject.
var stop = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`a an the and or but if then than to of in on at by for from with without into onto
		is are was were be been being do does did done doing have has had can could should would will shall may might must
		i me my we our you your it its this that these those there here what which who whom whose when where why how
		not no nor so too very just also only as about up down out over under again once all any both each few more most
		other some such own same get got make made use used using yacm please want need work works working see sees look find know tell like`) {
		stop[w] = true
	}
}

// words are the stems of the words of a text, without stop words.
func words(s string) []string {
	var out []string
	for _, f := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		if len(f) < 2 || stop[f] {
			continue
		}
		out = append(out, stem(f))
	}
	return out
}

// stem drops common English endings, enough to match "sessions" with
// "session" and "connecting" with "connect".
func stem(w string) string {
	for _, suf := range []string{"ing", "ed", "es", "s"} {
		if len(w) > len(suf)+3 && strings.HasSuffix(w, suf) {
			w = strings.TrimSuffix(w, suf)
			break
		}
	}
	return w
}

// Hit is a part of a section that answers a question.
type Hit struct {
	Section Section
	Name    string
	Text    string
	Score   float64
}

// Search returns the parts that best match the question, best first.
func (x *Index) Search(q string, n int) []Hit {
	terms := words(q)
	if len(terms) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var uniq []string
	for _, t := range terms {
		if !seen[t] {
			seen[t] = true
			uniq = append(uniq, t)
		}
	}
	phrase := strings.ToLower(strings.TrimSpace(q))
	var hits []Hit
	for _, s := range x.sections {
		for _, p := range s.parts {
			score, matched := 0.0, 0
			for _, t := range uniq {
				tf := p.words[t]
				if tf == 0 && !p.head[t] && !p.named[t] {
					continue
				}
				matched++
				// BM25: a word that is rare in the guide counts more, and a
				// long part (a big table) does not win by length alone.
				idf := math.Log(1 + (float64(x.parts)-float64(x.df[t])+.5)/(float64(x.df[t])+.5))
				w := 0.0
				if tf > 0 {
					const k1, b = 1.2, .75
					f := float64(tf)
					w = f * (k1 + 1) / (f + k1*(1-b+b*float64(p.size)/x.avg))
				}
				// A part named after the word (- **Jump hosts**) is about it;
				// a heading above it says less, as it covers many parts.
				if p.named[t] {
					w += 2
				}
				if p.head[t] {
					w += .5
				}
				score += w * idf
			}
			if matched == 0 {
				continue
			}
			// Parts that match more of the question come first.
			score *= float64(matched) / float64(len(uniq))
			if len(phrase) > 6 && strings.Contains(strings.ToLower(p.text), phrase) {
				score *= 1.5
			}
			hits = append(hits, Hit{Section: s, Name: p.name, Text: p.text, Score: score})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].Score > hits[j].Score })
	if len(hits) > n {
		hits = hits[:n]
	}
	return hits
}

// Find returns the section whose title (or last heading) best matches
// name: an exact heading first, then one containing it.
func (x *Index) Find(name string) (Section, bool) {
	n := strings.ToLower(strings.TrimSpace(name))
	if n == "" {
		return Section{}, false
	}
	for _, s := range x.sections {
		if strings.ToLower(s.Path[len(s.Path)-1]) == n || strings.ToLower(s.Title()) == n {
			return s, true
		}
	}
	for _, s := range x.sections {
		if strings.Contains(strings.ToLower(s.Title()), n) {
			return s, true
		}
	}
	return Section{}, false
}

// Answer is what the help tool returns for a question or a section: the
// matching parts with their place in the guide, within about max bytes,
// and the list of sections to ask for next.
func (x *Index) Answer(question, section string, max int) (string, bool) {
	var b strings.Builder
	if section != "" {
		s, ok := x.Find(section)
		if !ok {
			b.WriteString(fmt.Sprintf("No section %q in the guide.\n\n", section))
			x.contents(&b)
			return b.String(), true
		}
		text := s.Text
		// Subsections belong to the section too.
		for _, o := range x.sections {
			if o.Doc == s.Doc && len(o.Path) > len(s.Path) && strings.HasPrefix(o.Title(), s.Title()+" > ") {
				text += "\n\n" + strings.Repeat("#", len(o.Path)) + " " + o.Path[len(o.Path)-1] + "\n\n" + o.Text
			}
		}
		fmt.Fprintf(&b, "# %s\n\n", s.Title())
		if len(text) > max {
			text = text[:max] + "\n\n[cut here; ask about a part of it with question]"
		}
		b.WriteString(text)
		return b.String(), false
	}
	hits := x.Search(question, 6)
	if len(hits) == 0 {
		b.WriteString("Nothing in the guide matches that question. Try other words, or ask for a section:\n\n")
		x.contents(&b)
		return b.String(), false
	}
	used := 0
	for i, h := range hits {
		if i > 0 && used+len(h.Text) > max {
			break
		}
		title := h.Section.Title()
		if h.Name != "" {
			title += " > " + h.Name
		}
		text := h.Text
		if len(text) > max/3 {
			text = text[:max/3] + " [cut here; ask for the section for all of it]"
		}
		fmt.Fprintf(&b, "## %s\n\n%s\n\n", title, text)
		used += len(text)
	}
	b.WriteString("Ask for a whole section with section (name as below) when you need more:\n\n")
	x.contents(&b)
	return b.String(), false
}

// Contents lists the sections, one line per document.
func (x *Index) Contents() string {
	var b strings.Builder
	x.contents(&b)
	return b.String()
}

func (x *Index) contents(b *strings.Builder) {
	byDoc := map[string][]string{}
	var order []string
	for _, s := range x.sections {
		if len(s.Path) < 2 {
			continue
		}
		if _, ok := byDoc[s.Path[0]]; !ok {
			order = append(order, s.Path[0])
		}
		byDoc[s.Path[0]] = append(byDoc[s.Path[0]], strings.Join(s.Path[1:], " > "))
	}
	for _, d := range order {
		fmt.Fprintf(b, "- %s: %s\n", d, strings.Join(byDoc[d], "; "))
	}
}

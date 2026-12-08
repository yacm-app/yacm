// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package core

// Session logs in YACM: the index of log files (internal/logindex) and
// reading a log in a tab, a part at a time, so logs of hundreds of MB open
// at once.

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	wruntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"github.com/yacm-app/yacm/internal/applog"
	"github.com/yacm-app/yacm/internal/logindex"
	"github.com/yacm-app/yacm/internal/store"
)

type logState struct {
	mu      sync.Mutex
	idx     *logindex.Index
	path    string
	scanned bool
	lines   map[string]*lineIndex
	search  context.CancelFunc
}

// logIndex is session-logs.json of the current data folder.
func (a *App) logIndex() *logindex.Index {
	p := filepath.Join(a.dataDir, logindex.FileName)
	a.logs.mu.Lock()
	defer a.logs.mu.Unlock()
	if a.logs.idx == nil || a.logs.path != p {
		x, err := logindex.Open(p)
		if err != nil {
			applog.Warnf("session logs: %v", err)
		}
		a.logs.idx, a.logs.path, a.logs.scanned = x, p, false
		a.logs.lines = map[string]*lineIndex{}
	}
	return a.logs.idx
}

// indexLog records a log openLog created (t.mu is held).
func (a *App) indexLog(t *tab, path string, v store.LogNameValues) {
	n := t.node
	sid, name := n.ID, n.Name
	if strings.HasPrefix(n.ID, "quick-") {
		sid, name = "", "Quick connect: "+n.Name // no session to match
	} else if p := a.store.GroupPath(n); len(p) > 0 {
		name = strings.Join(append(p, n.Name), " / ")
	}
	id, err := a.logIndex().Add(logindex.Entry{
		SessionID: sid, Session: name, File: path, Start: v.Time, Host: v.Host, Protocol: v.Protocol,
		User: v.User, Ticket: v.Ticket, App: appVersion, Clear: a.store.Settings().LogSecretsInClear,
	})
	if err != nil {
		applog.Warnf("session logs: %v", err)
		return
	}
	t.logID = id
}

// endLog records the end of a tab's log.
func (a *App) endLog(t *tab) {
	t.mu.Lock()
	id := t.logID
	t.logID = ""
	t.mu.Unlock()
	if id != "" {
		_ = a.logIndex().Close(id, time.Now())
	}
}

// LogItem is a log in the list.
type LogItem struct {
	ID        string    `json:"id"`
	SessionID string    `json:"sessionId"`
	Session   string    `json:"session"` // folder / name now, or when written
	Exists    bool      `json:"exists"`  // the session is still there
	File      string    `json:"file"`
	Start     time.Time `json:"start"`
	End       time.Time `json:"end"`
	Host      string    `json:"host"`
	Protocol  string    `json:"protocol"`
	User      string    `json:"user"`
	Ticket    string    `json:"ticket"`
	Computer  string    `json:"computer"`
	Size      int64     `json:"size"`
	Missing   bool      `json:"missing"` // the file is gone
	Live      bool      `json:"live"`    // a tab writes it now
	ByName    bool      `json:"byName"`
	Clear     bool      `json:"clear"`
}

// LogFilter chooses logs: of a session, of the sessions in a folder, or
// all ("").
type LogFilter struct {
	SessionID string `json:"sessionId"`
	FolderID  string `json:"folderId"`
}

func (a *App) openLogs() map[string]string {
	open := map[string]string{} // log id -> tab id
	a.tabsMu.Lock()
	tabs := make([]*tab, 0, len(a.tabs))
	for _, t := range a.tabs {
		tabs = append(tabs, t)
	}
	a.tabsMu.Unlock()
	for _, t := range tabs {
		t.mu.Lock()
		if t.logID != "" {
			open[t.logID] = t.id
		}
		t.mu.Unlock()
	}
	return open
}

// logDirs are the folders logs may be in.
func (a *App) logDirs() ([]string, []logindex.Session) {
	dirs := []string{filepath.Join(a.dataDir, "logs")}
	if d := a.store.Settings().DefaultLogDir; d != "" {
		dirs = append(dirs, d)
	}
	var sessions []logindex.Session
	for _, n := range a.store.List() {
		if n.Session == nil {
			continue
		}
		if n.Session.LogDir != "" {
			dirs = append(dirs, n.Session.LogDir)
		}
		if !n.IsGroup {
			group := ""
			if p := a.store.GroupPath(n); len(p) > 0 {
				group = p[len(p)-1]
			}
			sessions = append(sessions, logindex.Session{ID: n.ID, Name: n.Name, Group: group})
		}
	}
	return dirs, sessions
}

// SessionLogs lists session logs, newest first. The first call in a run
// also looks for logs written before the index.
func (a *App) SessionLogs(f LogFilter) ([]LogItem, error) {
	x := a.logIndex()
	a.logs.mu.Lock()
	scan := !a.logs.scanned
	a.logs.scanned = true
	a.logs.mu.Unlock()
	if scan {
		dirs, sessions := a.logDirs()
		if n, err := x.Scan(dirs, sessions, 20000); err != nil && !errors.Is(err, logindex.ErrNewer) {
			applog.Warnf("session logs: %v", err)
		} else if n > 0 {
			applog.Infof("session logs: found %d older logs by name", n)
		}
	}
	want := map[string]bool{}
	if f.SessionID != "" {
		want[f.SessionID] = true
	}
	if f.FolderID != "" {
		for _, n := range a.store.List() {
			for id, i := n.ParentID, 0; id != "" && i < 64; i++ {
				if id == f.FolderID {
					want[n.ID] = true
					break
				}
				p, err := a.store.Get(id)
				if err != nil {
					break
				}
				id = p.ParentID
			}
		}
	}
	open := a.openLogs()
	live := map[string]bool{}
	for id := range open {
		live[id] = true
	}
	var out []LogItem
	for _, e := range x.All(live) {
		if (f.SessionID != "" || f.FolderID != "") && !want[e.SessionID] {
			continue
		}
		it := LogItem{ID: e.ID, SessionID: e.SessionID, Session: e.Session, File: e.File, Start: e.Start, End: e.End,
			Host: e.Host, Protocol: e.Protocol, User: e.User, Ticket: e.Ticket, Computer: e.Computer, Live: live[e.ID],
			ByName: e.ByName, Clear: e.Clear}
		if e.SessionID != "" {
			if n, err := a.store.Get(e.SessionID); err == nil {
				it.Exists = true
				it.Session = strings.Join(append(a.store.GroupPath(n), n.Name), " / ")
			}
		}
		if st, err := os.Stat(e.File); err == nil {
			it.Size = st.Size()
		} else {
			it.Missing = true
		}
		out = append(out, it)
	}
	return out, nil
}

// lineIndex is where each line of a log starts.
type lineIndex struct {
	mu   sync.Mutex
	offs []int64 // start of every line
	size int64   // bytes indexed
	mod  time.Time
}

// extend indexes what was added to the file since the last time (a log
// only grows; a smaller or rewritten file is indexed again).
func (l *lineIndex) extend(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if st.Size() < l.size || (st.Size() == l.size && !st.ModTime().Equal(l.mod) && l.size > 0 && st.ModTime().Before(l.mod)) {
		l.offs, l.size = nil, 0
	}
	if len(l.offs) == 0 {
		l.offs = []int64{0}
	}
	if st.Size() == l.size {
		l.mod = st.ModTime()
		return nil
	}
	if _, err := f.Seek(l.size, io.SeekStart); err != nil {
		return err
	}
	r := bufio.NewReaderSize(f, 1<<20)
	pos := l.size
	buf := make([]byte, 1<<20)
	for {
		n, err := r.Read(buf)
		for i := 0; i < n; i++ {
			if buf[i] == '\n' {
				l.offs = append(l.offs, pos+int64(i)+1)
			}
		}
		pos += int64(n)
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}
	l.size, l.mod = pos, st.ModTime()
	return nil
}

// count is the number of lines (a last line without a newline counts).
func (l *lineIndex) count() int {
	n := len(l.offs)
	if n > 0 && l.offs[n-1] == l.size {
		n--
	}
	return n
}

func (a *App) logLines(id string) (*lineIndex, logindex.Entry, error) {
	e, ok := a.logIndex().Get(id)
	if !ok {
		return nil, e, errors.New("no such log")
	}
	a.logs.mu.Lock()
	l := a.logs.lines[id]
	if l == nil {
		l = &lineIndex{}
		a.logs.lines[id] = l
	}
	a.logs.mu.Unlock()
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.extend(e.File); err != nil {
		return nil, e, err
	}
	return l, e, nil
}

// LogView is what a log tab needs to show a log.
type LogView struct {
	Lines int   `json:"lines"`
	Size  int64 `json:"size"`
	Live  bool  `json:"live"`
}

// SessionLogOpen indexes the lines of a log (again, as it grows).
func (a *App) SessionLogOpen(id string) (LogView, error) {
	l, _, err := a.logLines(id)
	if err != nil {
		return LogView{}, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	_, live := a.openLogs()[id]
	return LogView{Lines: l.count(), Size: l.size, Live: live}, nil
}

func cleanLine(b []byte) string {
	b = bytes.TrimRight(b, "\r\n")
	if !utf8.Valid(b) {
		return strings.ToValidUTF8(string(b), "�")
	}
	return string(b)
}

// SessionLogLines returns n lines from line from (0 first), at most 5000.
func (a *App) SessionLogLines(id string, from, n int) ([]string, error) {
	l, e, err := a.logLines(id)
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	total := l.count()
	if from < 0 {
		from = 0
	}
	n = min(n, 5000, total-from)
	if n <= 0 {
		l.mu.Unlock()
		return []string{}, nil
	}
	start := l.offs[from]
	end := l.size
	if from+n < len(l.offs) {
		end = l.offs[from+n]
	}
	l.mu.Unlock()
	f, err := os.Open(e.File)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	buf := make([]byte, end-start)
	if _, err := f.ReadAt(buf, start); err != nil && err != io.EOF {
		return nil, err
	}
	out := make([]string, 0, n)
	for len(buf) > 0 && len(out) < n {
		i := bytes.IndexByte(buf, '\n')
		if i < 0 {
			out = append(out, cleanLine(buf))
			break
		}
		out = append(out, cleanLine(buf[:i]))
		buf = buf[i+1:]
	}
	return out, nil
}

// SessionLogFind returns the lines (0 first) that hold what is looked for,
// at most 100000.
func (a *App) SessionLogFind(id, query string, isRegex, matchCase bool) ([]int, error) {
	if query == "" {
		return []int{}, nil
	}
	match, err := matcher(query, isRegex, matchCase)
	if err != nil {
		return nil, err
	}
	e, ok := a.logIndex().Get(id)
	if !ok {
		return nil, errors.New("no such log")
	}
	f, err := os.Open(e.File)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	out := []int{}
	for i := 0; sc.Scan(); i++ {
		if match(sc.Bytes()) {
			out = append(out, i)
			if len(out) >= 100000 {
				break
			}
		}
	}
	return out, nil
}

func matcher(query string, isRegex, matchCase bool) (func([]byte) bool, error) {
	if isRegex {
		if !matchCase {
			query = "(?i)" + query
		}
		re, err := regexp.Compile(query)
		if err != nil {
			return nil, err
		}
		return re.Match, nil
	}
	if matchCase {
		q := []byte(query)
		return func(b []byte) bool { return bytes.Contains(b, q) }, nil
	}
	q := bytes.ToLower([]byte(query))
	return func(b []byte) bool { return bytes.Contains(bytes.ToLower(b), q) }, nil
}

// LogHit is how often a log holds what was looked for.
type LogHit struct {
	ID    string `json:"id"`
	Count int    `json:"count"`
}

// SessionLogSearch looks for text inside the logs ids (all if none), at
// most a few minutes; SessionLogSearchStop stops it.
func (a *App) SessionLogSearch(query string, ids []string, isRegex, matchCase bool) ([]LogHit, error) {
	match, err := matcher(query, isRegex, matchCase)
	if err != nil || query == "" {
		return []LogHit{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	a.logs.mu.Lock()
	if a.logs.search != nil {
		a.logs.search()
	}
	a.logs.search = cancel
	a.logs.mu.Unlock()
	defer cancel()
	want := map[string]bool{}
	for _, id := range ids {
		want[id] = true
	}
	out := []LogHit{}
	for _, e := range a.logIndex().All(nil) {
		if len(ids) > 0 && !want[e.ID] {
			continue
		}
		if ctx.Err() != nil {
			return out, errors.New("the search was stopped")
		}
		f, err := os.Open(e.File)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<20), 16<<20)
		n := 0
		for sc.Scan() {
			if match(sc.Bytes()) {
				n++
			}
			if n%1024 == 0 && ctx.Err() != nil {
				break
			}
		}
		f.Close()
		if n > 0 {
			out = append(out, LogHit{ID: e.ID, Count: n})
		}
	}
	return out, nil
}

// SessionLogSearchStop stops a search inside the logs.
func (a *App) SessionLogSearchStop() {
	a.logs.mu.Lock()
	defer a.logs.mu.Unlock()
	if a.logs.search != nil {
		a.logs.search()
		a.logs.search = nil
	}
}

// SessionLogMatch ties a log to a session by hand.
func (a *App) SessionLogMatch(id, sessionID string) error {
	n, err := a.store.Get(sessionID)
	if err != nil {
		return err
	}
	if n.IsGroup || n.Session == nil {
		return errors.New("not a session")
	}
	return a.logIndex().Match(id, n.ID, strings.Join(append(a.store.GroupPath(n), n.Name), " / "))
}

// SessionLogForget removes a log from the list; the file stays.
func (a *App) SessionLogForget(id string) error {
	a.logs.mu.Lock()
	delete(a.logs.lines, id)
	a.logs.mu.Unlock()
	return a.logIndex().Forget(id)
}

// SessionLogReveal shows a log in the file manager.
func (a *App) SessionLogReveal(id string) error {
	e, ok := a.logIndex().Get(id)
	if !ok {
		return errors.New("no such log")
	}
	return a.RevealFile(e.File)
}

// SessionLogText returns a whole log (for Copy), up to 20 MB.
func (a *App) SessionLogText(id string) (string, error) {
	e, ok := a.logIndex().Get(id)
	if !ok {
		return "", errors.New("no such log")
	}
	st, err := os.Stat(e.File)
	if err != nil {
		return "", err
	}
	if st.Size() > 20<<20 {
		return "", errors.New("the log is over 20 MB: use Save as or Open folder")
	}
	b, err := os.ReadFile(e.File)
	return strings.ToValidUTF8(strings.ReplaceAll(string(b), "\r\n", "\n"), "�"), err
}

// SessionLogSaveAs copies a log to a file the user chooses.
func (a *App) SessionLogSaveAs(id string) (string, error) {
	e, ok := a.logIndex().Get(id)
	if !ok {
		return "", errors.New("no such log")
	}
	p, err := wruntime.SaveFileDialog(a.ctx, wruntime.SaveDialogOptions{Title: "Save the log as", DefaultFilename: filepath.Base(e.File)})
	if err != nil || p == "" {
		return "", err
	}
	src, err := os.Open(e.File)
	if err != nil {
		return "", err
	}
	defer src.Close()
	dst, err := os.OpenFile(p, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(dst, src); err != nil {
		dst.Close()
		return "", err
	}
	return p, dst.Close()
}

// TabLog returns the id of the log a tab writes ("" if none).
func (a *App) TabLog(tabID string) string {
	t, err := a.getTab(tabID)
	if err != nil {
		return ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.logID
}

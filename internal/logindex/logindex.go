// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

// Package logindex keeps session-logs.json: one entry per session log file
// (which session wrote it, when, to whom), so YACM finds the logs of a
// session after its name, folder or the file name template changed. Logs
// written before the index are found once by their file name. The index
// never holds what the logs say.
package logindex

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/yacm-app/yacm/internal/jsonx"
)

// Version of session-logs.json this build writes and reads.
const Version = 1

// Entry is one log file.
type Entry struct {
	ID        string        `json:"id"`
	SessionID string        `json:"sessionId,omitempty"` // "" = not matched to a session
	Session   string        `json:"session,omitempty"`   // its name (and folder) when the log was written
	File      string        `json:"file"`
	Start     time.Time     `json:"start"`
	End       time.Time     `json:"end,omitempty"`
	Host      string        `json:"host,omitempty"`
	Protocol  string        `json:"protocol,omitempty"`
	User      string        `json:"user,omitempty"`
	Ticket    string        `json:"ticket,omitempty"`
	Computer  string        `json:"computer,omitempty"`
	App       string        `json:"app,omitempty"`     // YACM version that wrote it
	Clear     bool          `json:"clear,omitempty"`   // secrets were not masked
	ByName    bool          `json:"byName,omitempty"`  // found by its file name, written before the index
	Matched   bool          `json:"matched,omitempty"` // matched to its session by hand
	Extra     jsonx.Unknown `json:"-"`
}

func (e *Entry) UnmarshalJSON(b []byte) error {
	type plain Entry
	return jsonx.Unmarshal(b, (*plain)(e), &e.Extra)
}

func (e Entry) MarshalJSON() ([]byte, error) {
	type plain Entry
	return jsonx.Marshal(plain(e), e.Extra)
}

type file struct {
	Version int      `json:"version"`
	Entries []*Entry `json:"entries"`
	// Scanned: the folders already searched for logs older than the index.
	Scanned []string      `json:"scanned,omitempty"`
	Extra   jsonx.Unknown `json:"-"`
}

func (f *file) UnmarshalJSON(b []byte) error {
	type plain file
	return jsonx.Unmarshal(b, (*plain)(f), &f.Extra)
}

func (f file) MarshalJSON() ([]byte, error) {
	type plain file
	return jsonx.Marshal(plain(f), f.Extra)
}

// ErrNewer: the file comes from a newer YACM; it is read but not written.
var ErrNewer = errors.New("session-logs.json is from a newer YACM")

// Index is session-logs.json.
type Index struct {
	path     string
	mu       sync.Mutex
	f        file
	readOnly bool
}

// Open reads the index (a missing file is an empty index).
func Open(path string) (*Index, error) {
	x := &Index{path: path, f: file{Version: Version}}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return x, nil
	}
	if err != nil {
		return x, err
	}
	if err := json.Unmarshal(b, &x.f); err != nil {
		// A damaged index is kept aside and started again.
		_ = os.Rename(path, path+".damaged")
		x.f = file{Version: Version}
		return x, nil
	}
	if x.f.Version > Version {
		x.readOnly = true
	}
	return x, nil
}

func (x *Index) saveLocked() error {
	if x.readOnly {
		return ErrNewer
	}
	if x.f.Version < Version {
		x.f.Version = Version
	}
	b, err := json.MarshalIndent(x.f, "", " ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(x.path), 0o700); err != nil {
		return err
	}
	tmp := x.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, x.path)
}

func newID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Add records a new log and returns its id.
func (x *Index) Add(e Entry) (string, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if e.ID == "" {
		e.ID = newID()
	}
	if e.Computer == "" {
		e.Computer, _ = os.Hostname()
	}
	x.f.Entries = append(x.f.Entries, &e)
	return e.ID, x.saveLocked()
}

// Close records the end of a log.
func (x *Index) Close(id string, end time.Time) error {
	x.mu.Lock()
	defer x.mu.Unlock()
	for _, e := range x.f.Entries {
		if e.ID == id {
			e.End = end
			return x.saveLocked()
		}
	}
	return nil
}

// All returns copies of the entries, newest first. An entry without an end
// (YACM stopped while it was written) gets the file's time as its end,
// unless it is in open (logs being written now).
func (x *Index) All(open map[string]bool) []Entry {
	x.mu.Lock()
	out := make([]Entry, 0, len(x.f.Entries))
	for _, e := range x.f.Entries {
		out = append(out, *e)
	}
	x.mu.Unlock()
	for i := range out {
		if out[i].End.IsZero() && !open[out[i].ID] {
			if st, err := os.Stat(out[i].File); err == nil {
				out[i].End = st.ModTime()
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Start.After(out[j].Start) })
	return out
}

// Get returns one entry.
func (x *Index) Get(id string) (Entry, bool) {
	x.mu.Lock()
	defer x.mu.Unlock()
	for _, e := range x.f.Entries {
		if e.ID == id {
			return *e, true
		}
	}
	return Entry{}, false
}

// Match ties a log to a session by hand.
func (x *Index) Match(id, sessionID, session string) error {
	x.mu.Lock()
	defer x.mu.Unlock()
	for _, e := range x.f.Entries {
		if e.ID == id {
			e.SessionID, e.Session, e.Matched = sessionID, session, true
			return x.saveLocked()
		}
	}
	return errors.New("no such log")
}

// Forget removes a log from the index; the file stays.
func (x *Index) Forget(id string) error {
	x.mu.Lock()
	defer x.mu.Unlock()
	for i, e := range x.f.Entries {
		if e.ID == id {
			x.f.Entries = append(x.f.Entries[:i], x.f.Entries[i+1:]...)
			return x.saveLocked()
		}
	}
	return nil
}

// Session is what the search for older logs knows of a session.
type Session struct {
	ID, Name, Group string // Group: the name of the folder it is in
}

// Scan looks for logs written before the index in dirs (each once) and
// adds them, matched to a session by their file name: <name>_… (the old
// name and the default template), the folder telling apart sessions of the
// same name. A log no session or more than one session fits is added
// without a session ("Not matched"). At most limit files per call.
func (x *Index) Scan(dirs []string, sessions []Session, limit int) (int, error) {
	x.mu.Lock()
	known := map[string]bool{}
	for _, e := range x.f.Entries {
		known[filepath.Clean(e.File)] = true
	}
	scanned := map[string]bool{}
	for _, d := range x.f.Scanned {
		scanned[filepath.Clean(d)] = true
	}
	x.mu.Unlock()

	var found []*Entry
	var done []string
	for _, dir := range dirs {
		dir = filepath.Clean(dir)
		if dir == "." || scanned[dir] {
			continue
		}
		scanned[dir] = true
		if _, err := os.Stat(dir); err != nil {
			continue // not there (yet): look again next time
		}
		done = append(done, dir)
		_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
			if err != nil || len(found) >= limit {
				if d != nil && d.IsDir() && err != nil {
					return filepath.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				if rel, _ := filepath.Rel(dir, p); strings.Count(rel, string(filepath.Separator)) > 6 {
					return filepath.SkipDir
				}
				return nil
			}
			ext := strings.ToLower(filepath.Ext(p))
			if ext != ".log" && ext != ".txt" || known[p] {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return nil
			}
			e := &Entry{ID: newID(), File: p, Start: info.ModTime(), End: info.ModTime(), ByName: true}
			if s, ok := matchName(filepath.Base(p), filepath.Base(filepath.Dir(p)), sessions); ok {
				e.SessionID, e.Session = s.ID, s.Name
			}
			found = append(found, e)
			known[p] = true
			return nil
		})
	}
	if len(found) == 0 && len(done) == 0 {
		return 0, nil
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	x.f.Entries = append(x.f.Entries, found...)
	x.f.Scanned = append(x.f.Scanned, done...)
	return len(found), x.saveLocked()
}

// matchName finds the one session whose name starts the file name.
func matchName(base, folder string, sessions []Session) (Session, bool) {
	best, bestLen, n := Session{}, 0, 0
	var same []Session
	for _, s := range sessions {
		for _, name := range []string{s.Name, safeName(s.Name)} {
			if name == "" || !strings.HasPrefix(base, name+"_") {
				continue
			}
			switch {
			case len(name) > bestLen:
				best, bestLen, n, same = s, len(name), 1, []Session{s}
			case len(name) == bestLen && s.ID != best.ID:
				n++
				same = append(same, s)
			}
			break
		}
	}
	if n == 1 {
		return best, true
	}
	// The same name in more than one folder: the log's folder decides.
	var hit []Session
	for _, s := range same {
		if s.Group != "" && (s.Group == folder || safeName(s.Group) == folder) {
			hit = append(hit, s)
		}
	}
	if len(hit) == 1 {
		return hit[0], true
	}
	return Session{}, false
}

// safeName is a name as the old file names wrote it (as core's unsafeName).
func safeName(s string) string { return unsafeName.ReplaceAllString(s, "_") }

var unsafeName = regexp.MustCompile(`[^\p{L}\p{N}._-]+`)

// FileName is the index in the data folder.
const FileName = "session-logs.json"

// Copy writes the index at from to to (moving the data folder). With
// oldLogs set, the logs under it went along to newLogs: their entries
// follow them.
func Copy(from, to, oldLogs, newLogs string) error {
	x, err := Open(from)
	if err != nil {
		return err
	}
	move := func(p string) string {
		if oldLogs == "" {
			return p
		}
		if rel, err := filepath.Rel(oldLogs, p); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return filepath.Join(newLogs, rel)
		}
		return p
	}
	for _, e := range x.f.Entries {
		e.File = move(e.File)
	}
	for i, d := range x.f.Scanned {
		x.f.Scanned[i] = move(d)
	}
	x.path, x.readOnly = to, false
	return x.saveLocked()
}

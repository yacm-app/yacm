// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package logindex

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func touch(t *testing.T, p string, when time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("R1#show clock\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(p, when, when)
}

func TestIndex(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session-logs.json")
	x, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	logf := filepath.Join(dir, "logs", "R1_20261201-101010.log")
	touch(t, logf, time.Now())
	start := time.Now().Add(-time.Hour)
	id, err := x.Add(Entry{SessionID: "s1", Session: "R1", File: logf, Start: start, Host: "10.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	// Open and not ended: no end yet; ended by a crash: the file's time.
	if all := x.All(map[string]bool{id: true}); len(all) != 1 || !all[0].End.IsZero() {
		t.Fatalf("open %+v", all)
	}
	if all := x.All(nil); all[0].End.IsZero() {
		t.Fatal("no end after a crash")
	}
	if err := x.Close(id, start.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	// Members of a newer YACM survive a round trip.
	b, _ := os.ReadFile(path)
	b = []byte(strings.Replace(string(b), `"id":`, `"future": 1, "id":`, 1))
	_ = os.WriteFile(path, b, 0o600)
	y, _ := Open(path)
	if err := y.Match(id, "s2", "R1 (copy)"); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(path)
	if !strings.Contains(string(b), `"future": 1`) {
		t.Fatalf("unknown member lost: %s", b)
	}
	e, _ := y.Get(id)
	if e.SessionID != "s2" || !e.Matched || !e.End.Equal(start.Add(time.Minute)) {
		t.Fatalf("entry %+v", e)
	}
	if err := y.Forget(id); err != nil || len(y.All(nil)) != 0 {
		t.Fatal("forget")
	}
	if _, err := os.Stat(logf); err != nil {
		t.Fatal("forget removed the file")
	}

	// A newer format is read but not written.
	_ = os.WriteFile(path, []byte(`{"version": 9, "entries": []}`), 0o600)
	z, _ := Open(path)
	if _, err := z.Add(Entry{File: "x"}); err != ErrNewer {
		t.Fatalf("newer: %v", err)
	}
}

func TestScanOldLogs(t *testing.T) {
	dir := t.TempDir()
	logs := filepath.Join(dir, "logs")
	old := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	touch(t, filepath.Join(logs, "core_sw_1_20261001-090000.log"), old)        // "core sw/1", old name
	touch(t, filepath.Join(logs, "Zagreb", "R1_2026-10-02_09-00-00.log"), old) // template, folder Zagreb
	touch(t, filepath.Join(logs, "Split", "R1_2026-10-02_10-00-00.log"), old)  // the other R1
	touch(t, filepath.Join(logs, "Lab", "R1_2026-10-03_10-00-00.log"), old)    // R1, but neither folder
	touch(t, filepath.Join(logs, "R10_20261001-090000.log"), old)              // R10, not R1
	touch(t, filepath.Join(logs, "notes.md"), old)                             // not a log
	sessions := []Session{{"a", "core sw/1", "Core"}, {"z", "R1", "Zagreb"}, {"s", "R1", "Split"}, {"t", "R10", ""}}

	x, _ := Open(filepath.Join(dir, "session-logs.json"))
	n, err := x.Scan([]string{logs, filepath.Join(dir, "missing")}, sessions, 1000)
	if err != nil || n != 5 {
		t.Fatalf("found %d: %v", n, err)
	}
	by := map[string]string{}
	for _, e := range x.All(nil) {
		if !e.ByName || !e.Start.Equal(old) {
			t.Errorf("entry %+v", e)
		}
		rel, _ := filepath.Rel(logs, e.File)
		by[filepath.ToSlash(rel)] = e.SessionID
	}
	want := map[string]string{"core_sw_1_20261001-090000.log": "a", "Zagreb/R1_2026-10-02_09-00-00.log": "z", "Split/R1_2026-10-02_10-00-00.log": "s", "Lab/R1_2026-10-03_10-00-00.log": "", "R10_20261001-090000.log": "t"}
	for k, v := range want {
		if got, ok := by[k]; !ok || got != v {
			t.Errorf("%s: %q (found %v), want %q", k, got, ok, v)
		}
	}
	// A folder is searched once.
	touch(t, filepath.Join(logs, "R1_20261101-090000.log"), old)
	if n, _ := x.Scan([]string{logs}, sessions, 1000); n != 0 {
		t.Fatalf("second scan found %d", n)
	}
	var f struct{ Scanned []string }
	b, _ := os.ReadFile(filepath.Join(dir, "session-logs.json"))
	_ = json.Unmarshal(b, &f)
	if len(f.Scanned) != 1 {
		t.Fatalf("scanned %v", f.Scanned)
	}
}

func TestCopyFollowsMovedLogs(t *testing.T) {
	from, to, other := t.TempDir(), t.TempDir(), t.TempDir()
	x, _ := Open(filepath.Join(from, FileName))
	moved := filepath.Join(from, "logs", "Zagreb", "R1.log")
	kept := filepath.Join(other, "R2.log")
	_, _ = x.Add(Entry{File: moved})
	_, _ = x.Add(Entry{File: kept})
	if err := Copy(filepath.Join(from, FileName), filepath.Join(to, FileName), filepath.Join(from, "logs"), filepath.Join(to, "logs")); err != nil {
		t.Fatal(err)
	}
	y, _ := Open(filepath.Join(to, FileName))
	got := map[string]bool{}
	for _, e := range y.All(nil) {
		got[e.File] = true
	}
	if !got[filepath.Join(to, "logs", "Zagreb", "R1.log")] || !got[kept] || len(got) != 2 {
		t.Fatalf("after the move: %v", got)
	}
}

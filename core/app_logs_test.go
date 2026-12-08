// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package core

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yacm-app/yacm/internal/store"
)

func TestSessionLogs(t *testing.T) {
	a := newTestApp(t)
	logs := t.TempDir()
	st := a.store.Settings()
	st.DefaultLogDir = logs
	_ = a.store.SetSettings(st)

	// A log written before the index, found by its name.
	old := filepath.Join(logs, "Zagreb", "core-sw1_2026-10-01_09-00-00.log")
	_ = os.MkdirAll(filepath.Dir(old), 0o700)
	_ = os.WriteFile(old, []byte("core-sw1#show version\n"), 0o600)

	g, _ := a.store.Upsert(&store.Node{Name: "Zagreb", IsGroup: true})
	n, _ := a.store.Upsert(&store.Node{Name: "core-sw1", ParentID: g.ID, Session: &store.Session{Protocol: store.ProtoSSH, Host: "10.0.0.1", LogToFile: true}})
	other, _ := a.store.Upsert(&store.Node{Name: "edge", Session: &store.Session{Protocol: store.ProtoSSH, Host: "10.0.0.2"}})

	tb := &tab{id: "t1", node: n}
	a.tabsMu.Lock()
	a.tabs["t1"] = tb
	a.tabsMu.Unlock()
	f := a.openLog(tb)
	if f == nil || tb.logID == "" {
		t.Fatal("log not indexed")
	}
	for i := 0; i < 3000; i++ {
		fmt.Fprintf(f, "line %d\r\n", i)
	}
	f.WriteString("no newline")

	if a.TabLog("t1") != tb.logID {
		t.Fatal("TabLog")
	}
	items, err := a.SessionLogs(LogFilter{SessionID: n.ID})
	if err != nil || len(items) != 2 {
		t.Fatalf("logs of the session: %+v %v", items, err)
	}
	if !items[0].Live || items[0].Session != "Zagreb / core-sw1" || items[0].Host != "10.0.0.1" || !items[1].ByName {
		t.Fatalf("items %+v", items)
	}
	if items, _ := a.SessionLogs(LogFilter{FolderID: g.ID}); len(items) != 2 {
		t.Fatalf("folder: %d", len(items))
	}
	if items, _ := a.SessionLogs(LogFilter{SessionID: other.ID}); len(items) != 0 {
		t.Fatalf("other: %d", len(items))
	}

	v, err := a.SessionLogOpen(tb.logID)
	if err != nil || v.Lines != 3001 || !v.Live {
		t.Fatalf("view %+v %v", v, err)
	}
	lines, _ := a.SessionLogLines(tb.logID, 2998, 10)
	if strings.Join(lines, "|") != "line 2998|line 2999|no newline" {
		t.Fatalf("lines %q", lines)
	}
	// The log grows; the index follows.
	f.WriteString(" now\nlast\n")
	if v, _ := a.SessionLogOpen(tb.logID); v.Lines != 3002 {
		t.Fatalf("grown: %+v", v)
	}
	if lines, _ := a.SessionLogLines(tb.logID, 3000, 5); strings.Join(lines, "|") != "no newline now|last" {
		t.Fatalf("grown lines %q", lines)
	}
	if hits, _ := a.SessionLogFind(tb.logID, "LINE 29[0-9]9", true, false); len(hits) != 10 || hits[0] != 2909 {
		t.Fatalf("find %v", hits)
	}
	if _, err := a.SessionLogFind(tb.logID, "(", true, false); err == nil {
		t.Fatal("bad pattern accepted")
	}
	hits, _ := a.SessionLogSearch("show version", nil, false, false)
	if len(hits) != 1 || hits[0].ID != items[1].ID {
		t.Fatalf("search %+v", hits)
	}

	// Closing the connection ends the log.
	tb.logF = f
	a.closeConn(tb, true)
	e, _ := a.logIndex().Get(items[0].ID)
	if e.End.IsZero() || time.Since(e.End) > time.Minute || a.TabLog("t1") != "" {
		t.Fatalf("not ended: %+v", e)
	}

	// Matching by hand and forgetting.
	if err := a.SessionLogMatch(items[1].ID, other.ID); err != nil {
		t.Fatal(err)
	}
	if items, _ := a.SessionLogs(LogFilter{SessionID: other.ID}); len(items) != 1 || items[0].Session != "edge" {
		t.Fatalf("matched %+v", items)
	}
	if err := a.SessionLogMatch(items[1].ID, g.ID); err == nil {
		t.Fatal("matched to a folder")
	}
	if err := a.SessionLogForget(items[1].ID); err != nil {
		t.Fatal(err)
	}
	if all, _ := a.SessionLogs(LogFilter{}); len(all) != 1 {
		t.Fatalf("after forget %d", len(all))
	}
	if _, err := os.Stat(old); err != nil {
		t.Fatal("forget removed the file")
	}
}

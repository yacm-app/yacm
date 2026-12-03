// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package core

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/yacm-app/yacm/internal/netbox"
	"github.com/yacm-app/yacm/internal/store"
)

type fakeNetBox struct {
	mu      sync.Mutex
	devices []string // JSON objects
}

func (f *fakeNetBox) set(devs ...string) {
	f.mu.Lock()
	f.devices = devs
	f.mu.Unlock()
}

func (f *fakeNetBox) serve(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Token t0k" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/api/dcim/devices/" {
			fmt.Fprint(w, `{"count":0,"next":null,"results":[]}`)
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		fmt.Fprintf(w, `{"count":%d,"next":null,"results":[%s]}`, len(f.devices), strings.Join(f.devices, ","))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func nbDevice(id int, name, site, ip string) string {
	return fmt.Sprintf(`{"id":%d,"name":%q,"site":{"name":%q},"status":{"value":"active"},"primary_ip":{"address":"%s/24"}}`, id, name, site, ip)
}

func childByName(a *App, parent, name string) *store.Node {
	for _, n := range a.store.List() {
		if n.ParentID == parent && n.Name == name {
			return n
		}
	}
	return nil
}

func names(ch []NetBoxChange) []string {
	var out []string
	for _, c := range ch {
		out = append(out, c.Name)
	}
	return out
}

func TestNetBoxSync(t *testing.T) {
	a := newTestApp(t)
	nb := &fakeNetBox{}
	srv := nb.serve(t)
	url := srv.URL + "/api/"
	nb.set(nbDevice(1, "sw-a", "Zagreb", "10.0.0.1"), nbDevice(2, "sw-b", "Zagreb", "10.0.0.2"))

	rep, err := a.NetBoxImport(NetBoxRequest{Query: netbox.Query{URL: url, Token: "t0k"}, GroupBy: netbox.GroupBySite, Protocol: "ssh",
		ImportTarget: ImportTarget{GroupName: "DC", User: "jsmith"}})
	if err != nil || rep.Sessions != 2 {
		t.Fatalf("import: %+v %v", rep, err)
	}
	g := childByName(a, "", "DC")
	if g == nil || g.NetBox == nil || g.NetBox.URL != url || g.NetBox.User != "jsmith" {
		t.Fatalf("the import group does not remember its query: %+v", g)
	}
	zg := childByName(a, g.ID, "Zagreb")
	swa, swb := childByName(a, zg.ID, "sw-a"), childByName(a, zg.ID, "sw-b")
	if swa.Session.NetBoxID != "device/1" || swb.Session.NetBoxID != "device/2" {
		t.Fatalf("NetBox IDs: %q %q", swa.Session.NetBoxID, swb.Session.NetBoxID)
	}
	// A setting you changed stays.
	swa.Session.Port = 2222
	if _, err := a.SaveNode(*swa, nil); err != nil {
		t.Fatal(err)
	}

	// In NetBox: sw-a has a new address, sw-b is gone, two devices are new.
	nb.set(nbDevice(1, "sw-a", "Zagreb", "10.0.0.11"), nbDevice(3, "sw-c", "Zagreb", "10.0.0.3"), nbDevice(4, "sw-d", "Split", "10.0.1.4"))
	req := NetBoxSyncRequest{GroupID: g.ID, NetBoxRequest: NetBoxRequest{Query: netbox.Query{Token: "t0k"}}}
	plan, err := a.NetBoxSyncPreview(req)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(names(plan.Moved), []string{"sw-a"}) || !slices.Equal(names(plan.Gone), []string{"sw-b"}) ||
		!slices.Equal(names(plan.New), []string{"sw-c", "sw-d"}) || plan.Devices != 3 {
		t.Fatalf("plan: %+v", plan)
	}
	if n := childByName(a, zg.ID, "sw-a"); n.Session.Host != "10.0.0.1" {
		t.Fatal("the preview changed a session")
	}
	if _, err := a.NetBoxSync(req); err != nil {
		t.Fatal(err)
	}
	swa = childByName(a, zg.ID, "sw-a")
	if swa.Session.Host != "10.0.0.11" || swa.Session.Port != 2222 {
		t.Fatalf("sw-a: %+v", swa.Session)
	}
	swb = childByName(a, zg.ID, "sw-b")
	if swb == nil || !slices.Contains(swb.Session.Clusters, store.NotInNetBox) {
		t.Fatalf("sw-b must stay, tagged: %+v", swb)
	}
	if c := childByName(a, zg.ID, "sw-c"); c == nil || c.Session.NetBoxID != "device/3" || c.Session.User != "jsmith" {
		t.Fatalf("sw-c must go into the existing Zagreb folder: %+v", c)
	}
	split := childByName(a, g.ID, "Split")
	if split == nil || childByName(a, split.ID, "sw-d") == nil {
		t.Fatal("sw-d must go into a new Split folder")
	}
	var zagrebs int
	for _, n := range a.store.List() {
		if n.Name == "Zagreb" {
			zagrebs++
		}
	}
	if zagrebs != 1 {
		t.Fatalf("%d Zagreb folders", zagrebs)
	}
	if g = childByName(a, "", "DC"); g.NetBox.Synced.IsZero() {
		t.Fatal("no sync time")
	}

	// sw-b is back; nothing else changes.
	nb.set(nbDevice(1, "sw-a", "Zagreb", "10.0.0.11"), nbDevice(2, "sw-b", "Zagreb", "10.0.0.2"), nbDevice(3, "sw-c", "Zagreb", "10.0.0.3"), nbDevice(4, "sw-d", "Split", "10.0.1.4"))
	plan, err = a.NetBoxSync(req)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(names(plan.Back), []string{"sw-b"}) || len(plan.New)+len(plan.Moved)+len(plan.Gone) != 0 || plan.Same != 3 {
		t.Fatalf("plan: %+v", plan)
	}
	if n := childByName(a, zg.ID, "sw-b"); slices.Contains(n.Session.Clusters, store.NotInNetBox) {
		t.Fatal("the tag stayed")
	}

	// A copy of a synchronised session is not tied to NetBox.
	dup, err := a.DuplicateNode(swa.ID)
	if err != nil || dup.Session.NetBoxID != "" {
		t.Fatalf("copy: %v %q", err, dup.Session.NetBoxID)
	}

	// NetBox returning nothing changes nothing.
	nb.set()
	if _, err := a.NetBoxSync(req); err == nil {
		t.Fatal("an empty answer was applied")
	}
}

// A folder made before 1.3 (or by hand) is linked on its first sync: its
// sessions are matched by name, then by address.
func TestNetBoxSyncLinksAnOldFolder(t *testing.T) {
	a := newTestApp(t)
	nb := &fakeNetBox{}
	srv := nb.serve(t)
	g, err := a.SaveNode(store.Node{IsGroup: true, Name: "Old"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range [][2]string{{"Core-1", "10.1.0.1"}, {"edge", "10.1.0.9"}, {"lab-box", "192.0.2.5"}} {
		if _, err := a.SaveNode(store.Node{ParentID: g.ID, Name: s[0], Session: &store.Session{Protocol: store.ProtoSSH, Host: s[1]}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	nb.set(nbDevice(10, "core-1", "HQ", "10.1.0.1"), nbDevice(11, "edge-router", "HQ", "10.1.0.9"), nbDevice(12, "new-sw", "HQ", "10.1.0.12"))
	req := NetBoxSyncRequest{GroupID: g.ID, NetBoxRequest: NetBoxRequest{Query: netbox.Query{URL: srv.URL + "/api/", Token: "t0k"}, GroupBy: netbox.GroupByNone, Protocol: "ssh"}}
	if _, err := a.NetBoxSyncPreview(NetBoxSyncRequest{GroupID: g.ID}); err == nil {
		t.Fatal("a folder without a link needs the address")
	}
	plan, err := a.NetBoxSync(req)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(names(plan.Linked), []string{"Core-1", "edge"}) || !slices.Equal(names(plan.New), []string{"new-sw"}) || len(plan.Gone) != 0 {
		t.Fatalf("plan: %+v", plan)
	}
	if n := childByName(a, g.ID, "edge"); n.Session.NetBoxID != "device/11" || n.Name != "edge" {
		t.Fatalf("edge: %+v", n.Session)
	}
	if n := childByName(a, g.ID, "lab-box"); n.Session.NetBoxID != "" || len(n.Session.Clusters) != 0 {
		t.Fatal("a session of your own was touched")
	}
	if n := childByName(a, "", "Old"); n.NetBox == nil {
		t.Fatal("no link after the first sync")
	}
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package core

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/yacm-app/yacm/internal/applog"
	"github.com/yacm-app/yacm/internal/netbox"
	"github.com/yacm-app/yacm/internal/store"
)

// ---- NetBox synchronisation ------------------------------------------------------
//
// A group made by Import > From NetBox remembers its query (store.NetBoxLink)
// and its sessions their NetBox object (Session.NetBoxID). Synchronising
// reads NetBox again and, after a preview: adds sessions for new devices,
// changes the address of sessions whose device has another primary IP, and
// tags sessions whose device is gone ("Not in NetBox") instead of deleting
// them. A group without a link (an import from before 1.3, or sessions
// added by hand) gets one: its sessions are matched by name, then address.
// Names and every other setting are left as you have them.

// NetBoxSyncRequest synchronises a group. With Query.URL empty the group's
// stored query is used; otherwise the query is (re)set from the request.
type NetBoxSyncRequest struct {
	GroupID string `json:"groupId"`
	NetBoxRequest
}

// NetBoxChange is one session in a synchronisation plan.
type NetBoxChange struct {
	SessionID string `json:"sessionId,omitempty"`
	Name      string `json:"name"`
	From      string `json:"from,omitempty"`
	To        string `json:"to,omitempty"`
}

// NetBoxSyncPlan is what a synchronisation changes (or changed).
type NetBoxSyncPlan struct {
	Link    *store.NetBoxLink `json:"link"`
	Devices int               `json:"devices"` // in NetBox for the query
	Same    int               `json:"same"`    // sessions that stay as they are
	New     []NetBoxChange    `json:"new"`     // devices that become sessions
	Moved   []NetBoxChange    `json:"moved"`   // sessions whose address changes
	Gone    []NetBoxChange    `json:"gone"`    // sessions tagged Not in NetBox
	Back    []NetBoxChange    `json:"back"`    // sessions whose device is back
	Linked  []NetBoxChange    `json:"linked"`  // sessions matched by name or address
}

// NetBoxSyncInfo describes a group for the synchronisation dialog.
type NetBoxSyncInfo struct {
	GroupName string            `json:"groupName"`
	Link      *store.NetBoxLink `json:"link"`
	Sessions  int               `json:"sessions"`
	HasToken  bool              `json:"hasToken"` // a saved token goes to the link's address
}

// NetBoxSyncInfo returns a group's NetBox link, if any.
func (a *App) NetBoxSyncInfo(groupID string) (*NetBoxSyncInfo, error) {
	g, kids, err := a.syncGroup(groupID)
	if err != nil {
		return nil, err
	}
	info := &NetBoxSyncInfo{GroupName: g.Name, Link: g.NetBox}
	for _, n := range kids {
		if n.Session != nil {
			info.Sessions++
		}
	}
	url := a.store.Settings().NetBoxURL
	if g.NetBox != nil {
		url = g.NetBox.URL
	}
	info.HasToken = a.vault.Has(netboxTokenKey) && sameURL(url, a.store.Settings().NetBoxURL)
	return info, nil
}

// NetBoxSyncPreview reads NetBox and shows what a synchronisation would do.
func (a *App) NetBoxSyncPreview(req NetBoxSyncRequest) (*NetBoxSyncPlan, error) {
	plan, _, err := a.netboxPlan(&req)
	return plan, err
}

// NetBoxSync reads NetBox again and applies the plan.
func (a *App) NetBoxSync(req NetBoxSyncRequest) (retPlan *NetBoxSyncPlan, err error) {
	defer logOp("synchronise with NetBox", &err)
	plan, act, err := a.netboxPlan(&req)
	if err != nil {
		return nil, err
	}
	a.snapshot("before synchronising with NetBox")
	if err := a.store.ApplyImport(act.insert, act.update, nil); err != nil {
		return nil, err
	}
	link := *plan.Link
	link.Synced = time.Now().UTC()
	if err := a.store.SetNetBoxLink(req.GroupID, &link); err != nil {
		return nil, err
	}
	plan.Link = &link
	applog.Infof("NetBox sync of %q: %d new, %d moved, %d gone, %d back, %d linked",
		act.group, len(plan.New), len(plan.Moved), len(plan.Gone), len(plan.Back), len(plan.Linked))
	return plan, nil
}

type syncActions struct {
	group          string
	insert, update []*store.Node
}

// syncGroup returns an own group and everything in it.
func (a *App) syncGroup(id string) (*store.Node, []*store.Node, error) {
	g, err := a.store.Get(id)
	if err != nil {
		return nil, nil, err
	}
	if !g.IsGroup {
		return nil, nil, errors.New("only folders can be synchronised with NetBox")
	}
	if g.Library != "" {
		return nil, nil, errors.New("a team library is read-only; synchronise it where it is published")
	}
	all := a.store.List()
	parent := map[string]string{}
	for _, n := range all {
		parent[n.ID] = n.ParentID
	}
	inside := func(id string) bool {
		for p := parent[id]; p != ""; p = parent[p] {
			if p == g.ID {
				return true
			}
		}
		return false
	}
	var kids []*store.Node
	for _, n := range all {
		if n.Library == "" && inside(n.ID) {
			kids = append(kids, n)
		}
	}
	return g, kids, nil
}

func sameURL(a, b string) bool {
	norm := func(s string) string { return strings.TrimRight(strings.TrimSpace(s), "/") }
	return strings.EqualFold(norm(a), norm(b))
}

func (a *App) netboxPlan(req *NetBoxSyncRequest) (*NetBoxSyncPlan, *syncActions, error) {
	g, kids, err := a.syncGroup(req.GroupID)
	if err != nil {
		return nil, nil, err
	}
	// The query: the request's, or the group's own.
	var link store.NetBoxLink
	switch {
	case strings.TrimSpace(req.URL) != "":
		link = store.NetBoxLink{URL: strings.TrimSpace(req.URL), Site: strings.TrimSpace(req.Site), Role: strings.TrimSpace(req.Role),
			Tag: strings.TrimSpace(req.Tag), Status: req.Status, IncludeVMs: req.IncludeVMs, InsecureTLS: req.InsecureTLS,
			GroupBy: req.GroupBy, Protocol: store.Protocol(req.Protocol), Port: req.Port, User: strings.TrimSpace(req.User)}
		if g.NetBox != nil {
			link.Synced = g.NetBox.Synced
			link.Extra = g.NetBox.Extra
		}
	case g.NetBox != nil:
		link = *g.NetBox
	default:
		return nil, nil, errors.New("this folder is not linked to NetBox yet: enter the NetBox address and query")
	}
	if link.Protocol != store.ProtoTelnet {
		link.Protocol = store.ProtoSSH
	}
	if link.GroupBy == "" {
		link.GroupBy = netbox.GroupBySite
	}
	q := NetBoxRequest{Query: netbox.Query{URL: link.URL, Token: req.Token, Site: link.Site, Role: link.Role, Tag: link.Tag,
		Status: link.Status, IncludeVMs: link.IncludeVMs, InsecureTLS: link.InsecureTLS}, SaveToken: req.SaveToken}
	devs, err := a.netboxFetch(&q)
	if err != nil {
		return nil, nil, err
	}
	if len(devs) == 0 {
		return nil, nil, errors.New("NetBox has no devices with a primary IP address for this query; nothing was changed")
	}

	plan := &NetBoxSyncPlan{Link: &link, Devices: len(devs)}
	act := &syncActions{group: g.Name}
	changed := map[string]*store.Node{} // session ID -> its new version
	edit := func(n *store.Node) *store.Node {
		if c, ok := changed[n.ID]; ok {
			return c
		}
		c := cloneNode(n)
		changed[n.ID] = c
		return c
	}

	// Sessions that already know their NetBox object; a second session with
	// the same object (a copy from before) counts as not linked.
	byKey := map[string]*store.Node{}
	var free []*store.Node
	for _, n := range kids {
		if n.Session == nil || !store.KnownProtocol(n.Session.Protocol) {
			continue
		}
		if k := n.Session.NetBoxID; k != "" && byKey[k] == nil {
			byKey[k] = n
		} else {
			free = append(free, n)
		}
	}
	taken := map[string]bool{}
	match := func(d netbox.Device) *store.Node {
		pick := func(ok func(n *store.Node) bool) *store.Node {
			var hit *store.Node
			for _, n := range free {
				if !taken[n.ID] && ok(n) {
					if hit != nil {
						return nil // not unique
					}
					hit = n
				}
			}
			return hit
		}
		if n := pick(func(n *store.Node) bool { return strings.EqualFold(n.Name, d.Name) }); n != nil {
			return n
		}
		if d.Host == "" {
			return nil
		}
		return pick(func(n *store.Node) bool { return strings.EqualFold(n.Session.Host, d.Host) })
	}

	seen := map[string]bool{}
	var fresh []netbox.Device
	for _, d := range devs {
		key := d.Key()
		seen[key] = true
		n := byKey[key]
		if n == nil {
			if n = match(d); n != nil {
				taken[n.ID] = true
				edit(n).Session.NetBoxID = key
				plan.Linked = append(plan.Linked, NetBoxChange{SessionID: n.ID, Name: n.Name, To: d.Name})
			}
		}
		if n == nil {
			fresh = append(fresh, d)
			plan.New = append(plan.New, NetBoxChange{Name: d.Name, To: d.Host})
			continue
		}
		same := true
		if d.Host != "" && !strings.EqualFold(n.Session.Host, d.Host) {
			edit(n).Session.Host = d.Host
			plan.Moved = append(plan.Moved, NetBoxChange{SessionID: n.ID, Name: n.Name, From: n.Session.Host, To: d.Host})
			same = false
		}
		if slices.Contains(n.Session.Clusters, store.NotInNetBox) {
			c := edit(n)
			c.Session.Clusters = slices.DeleteFunc(c.Session.Clusters, func(t string) bool { return t == store.NotInNetBox })
			plan.Back = append(plan.Back, NetBoxChange{SessionID: n.ID, Name: n.Name})
			same = false
		}
		if same && byKey[key] == n {
			plan.Same++
		}
	}
	for key, n := range byKey {
		if seen[key] || slices.Contains(n.Session.Clusters, store.NotInNetBox) {
			continue
		}
		c := edit(n)
		c.Session.Clusters = append(c.Session.Clusters, store.NotInNetBox)
		plan.Gone = append(plan.Gone, NetBoxChange{SessionID: n.ID, Name: n.Name, From: n.Session.Host})
	}
	sortChanges(plan.Linked, plan.Moved, plan.Gone, plan.Back, plan.New)

	// New devices go where an import would put them, into the subgroups
	// that are already there.
	groups := map[string]string{}
	for _, n := range kids {
		if n.IsGroup {
			groups[n.ParentID+"\x00"+strings.ToLower(n.Name)] = n.ID
		}
	}
	find := func(parent, name string) (string, bool) {
		id, ok := groups[parent+"\x00"+strings.ToLower(name)]
		return id, ok
	}
	act.insert = netbox.BuildNodesInto(fresh, g.ID, link.GroupBy, link.Protocol, link.Port, find)
	for _, n := range act.insert {
		if n.Session != nil {
			n.Session.User = link.User
		}
	}
	for _, c := range changed {
		if err := store.Validate(c); err != nil {
			return nil, nil, fmt.Errorf("%s: %w", c.Name, err)
		}
		act.update = append(act.update, c)
	}
	return plan, act, nil
}

func cloneNode(n *store.Node) *store.Node {
	c := *n
	if n.Session != nil {
		s := *n.Session
		s.Clusters = slices.Clone(n.Session.Clusters)
		c.Session = &s
	}
	return &c
}

func sortChanges(lists ...[]NetBoxChange) {
	for _, l := range lists {
		slices.SortFunc(l, func(x, y NetBoxChange) int { return strings.Compare(strings.ToLower(x.Name), strings.ToLower(y.Name)) })
	}
}

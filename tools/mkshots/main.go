// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

// mkshots writes shots.yacm: the sessions shown in the screenshots of the
// website and the README. The network devices are demo devices on
// loopback addresses, reached on the usual ports 22 and 23 (shots.sh
// starts them and forwards those ports to theirs); the desktops and web pages
// point at documentation addresses (192.0.2.x) to be changed to a lab
// machine before a screenshot. Import it with the export password
// shots-export-pw.
package main

import (
	"fmt"
	"os"

	"github.com/yacm-app/yacm/internal/exchange"
	"github.com/yacm-app/yacm/internal/store"
)

// Devices are the demo devices shots.sh starts: name and address. They
// listen on 2222 (SSH) and 2323 (telnet); the sessions use 22 and 23.
// "mkshots -devices" lists them for shots.sh.
var Devices = []struct{ Name, Addr string }{
	{"dc1-core-01", "10.10.0.1"}, {"dc1-core-02", "10.10.0.2"},
	{"dc1-leaf-01", "10.10.1.11"}, {"dc1-leaf-02", "10.10.1.12"}, {"dc1-leaf-03", "10.10.1.13"}, {"dc1-leaf-04", "10.10.1.14"},
	{"dc1-fw-01", "10.10.2.1"},
	{"br-berlin-rtr", "10.40.1.1"}, {"br-amsterdam-rtr", "10.40.2.1"}, {"br-lisbon-rtr", "10.40.3.1"}, {"br-vienna-rtr", "10.40.4.1"},
	{"lab-c2950", "10.99.0.5"}, {"oob-console-01", "10.99.0.10"},
}

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: mkshots shots.yacm | mkshots -devices")
		os.Exit(2)
	}
	if os.Args[1] == "-devices" {
		for _, d := range Devices {
			fmt.Println(d.Name, d.Addr)
		}
		return
	}
	lab := &store.Credential{ID: "cred-net", Name: "Network admin", User: "admin", Auth: store.AuthPassword}
	group := func(id, parent, name, color string, d *store.GroupDefaults) *store.Node {
		return &store.Node{ID: id, ParentID: parent, IsGroup: true, Expanded: true, Name: name, Color: color, Defaults: d}
	}
	addr := map[string]string{}
	for _, d := range Devices {
		addr[d.Name] = d.Addr
	}
	ssh := func(parent, name string, tags ...string) *store.Node {
		return &store.Node{ID: name, ParentID: parent, Name: name, Session: &store.Session{Protocol: store.ProtoSSH, Host: addr[name], Port: 22,
			Auth: store.AuthPassword, CredentialID: store.Inherit, JumpVia: store.Inherit, Algorithms: store.Inherit, KeepAlive: 30, Clusters: tags}}
	}
	net := &store.GroupDefaults{CredentialID: "cred-net"}
	nodes := []*store.Node{
		group("dc", "", "Data centre", "blue", net),
		group("core", "dc", "Core", "", nil), ssh("core", "dc1-core-01", "CORE"), ssh("core", "dc1-core-02", "CORE"),
		group("leaf", "dc", "Leaf switches", "", nil),
		ssh("leaf", "dc1-leaf-01", "LEAF"), ssh("leaf", "dc1-leaf-02", "LEAF"), ssh("leaf", "dc1-leaf-03", "LEAF"), ssh("leaf", "dc1-leaf-04", "LEAF"),
		group("fw", "dc", "Firewalls", "red", nil), ssh("fw", "dc1-fw-01"),
		{ID: "dc1-fw-01-web", ParentID: "fw", Name: "dc1-fw-01 (web)", Session: &store.Session{Protocol: store.ProtoWeb, Host: "192.0.2.10",
			Web: &store.WebOptions{Scheme: "https"}, CredentialID: store.Inherit, JumpVia: store.Inherit}},
		group("br", "", "Branch offices", "green", net),
		ssh("br", "br-berlin-rtr", "BRANCH"), ssh("br", "br-amsterdam-rtr", "BRANCH"), ssh("br", "br-lisbon-rtr", "BRANCH"), ssh("br", "br-vienna-rtr", "BRANCH"),
		group("srv", "", "Servers and desktops", "purple", nil),
		{ID: "win-mgmt-01", ParentID: "srv", Name: "win-mgmt-01", Session: &store.Session{Protocol: store.ProtoRDP, Host: "192.0.2.20", Port: 3389,
			RDP: &store.RDPOptions{}, JumpVia: store.Inherit}},
		{ID: "ops-desktop", ParentID: "srv", Name: "ops-desktop (VNC)", Session: &store.Session{Protocol: store.ProtoVNC, Host: "192.0.2.30", Port: 5900,
			VNC: &store.VNCOptions{}, JumpVia: store.Inherit}},
		{ID: "local-shell", ParentID: "srv", Name: "Local shell", Session: &store.Session{Protocol: store.ProtoLocal, Local: &store.LocalOptions{Kind: "shell"}}},
		group("lab", "", "Lab and consoles", "yellow", net),
		{ID: "lab-c2950", ParentID: "lab", Name: "lab-c2950", Session: &store.Session{Protocol: store.ProtoTelnet, Host: "10.99.0.5", Port: 23,
			CredentialID: store.Inherit, JumpVia: store.Inherit, Expect: []store.ExpectRule{
				{ID: "u", Active: true, Expect: "[Uu]sername:\\s*$", Send: "<USER>", Return: true, OnFail: "stop"},
				{ID: "p", Active: true, Expect: "[Pp]assword:\\s*$", Send: "<PASS>", Return: true, OnFail: "stop"},
			}}},
		ssh("lab", "oob-console-01"),
	}
	// Keep the order above (the tree sorts nodes of the same order by name).
	for i, n := range nodes {
		n.Order = i
	}
	secrets := map[string]string{store.SecretCredPassword("cred-net"): "cisco123"}
	f, err := exchange.Build("YACM screenshots", nodes, []*store.Credential{lab}, "Shots", secrets,
		exchange.ExportOptions{IncludeSecrets: true, Password: "shots-export-pw"}, nil, nil)
	if err != nil {
		panic(err)
	}
	data, _ := f.Marshal()
	if err := os.WriteFile(os.Args[1], data, 0o600); err != nil {
		panic(err)
	}
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package main

import (
	"bufio"
	"fmt"
	"io"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/yacm-app/yacm/internal/fakedevice"
)

// The pretend router has a small state that hangs together, so an AI
// assistant (or a person) can find out what is going on: GigabitEthernet2
// was shut down from the configuration two days ago, the logs say so, and
// "no shutdown" in configuration mode brings it up again. BGP neighbour
// 10.255.0.3 is up but has no "neighbor" line in the configuration:
// something to find.

type router struct {
	mu       sync.Mutex
	gi2Up    bool
	shutAt   time.Time
	extraLog []string
}

var rtr = &router{shutAt: time.Now().Add(-51*time.Hour - 17*time.Minute)}

// stamp is a log time as IOS writes it.
func stamp(t time.Time) string { return "*" + t.Format("Jan _2 15:04:05.000") }

// iface is the full name of an interface written in any IOS short form
// (gi2, Gi2, g2, GigabitEthernet2, lo0), or "" for one the router lacks.
func iface(s string) string {
	s = strings.ToLower(strings.ReplaceAll(s, " ", ""))
	for _, p := range []struct{ short, full string }{{"gigabitethernet", "GigabitEthernet"}, {"loopback", "Loopback"}} {
		i := 0
		for i < len(s) && i < len(p.short) && s[i] == p.short[i] {
			i++
		}
		if i == 0 || i == len(s) {
			continue
		}
		name := p.full + s[i:]
		switch name {
		case "GigabitEthernet1", "GigabitEthernet2", "Loopback0":
			return name
		}
	}
	return ""
}

func (r *router) up() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.gi2Up
}

// setGi2 changes GigabitEthernet2 from configuration mode and logs it.
func (r *router) setGi2(up bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.gi2Up == up {
		return
	}
	r.gi2Up = up
	now := time.Now()
	if up {
		r.extraLog = append(r.extraLog,
			fmt.Sprintf("%s: %%LINK-3-UPDOWN: Interface GigabitEthernet2, changed state to up", stamp(now)),
			fmt.Sprintf("%s: %%LINEPROTO-5-UPDOWN: Line protocol on Interface GigabitEthernet2, changed state to up", stamp(now.Add(time.Second))))
	} else {
		r.shutAt = now
		r.extraLog = append(r.extraLog,
			fmt.Sprintf("%s: %%LINK-5-CHANGED: Interface GigabitEthernet2, changed state to administratively down", stamp(now)),
			fmt.Sprintf("%s: %%LINEPROTO-5-UPDOWN: Line protocol on Interface GigabitEthernet2, changed state to down", stamp(now.Add(time.Second))))
	}
}

func (r *router) configured() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.extraLog = append(r.extraLog, fmt.Sprintf("%s: %%SYS-5-CONFIG_I: Configured from console by admin on vty0 (127.0.0.1)", stamp(time.Now())))
}

func (r *router) logLines() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	boot := time.Now().Add(-30 * 24 * time.Hour)
	s := r.shutAt
	lines := []string{
		fmt.Sprintf("%s: %%BGP-5-ADJCHANGE: neighbor 10.255.0.2 Up", stamp(boot.Add(2*time.Minute))),
		fmt.Sprintf("%s: %%BGP-5-ADJCHANGE: neighbor 10.255.0.3 Up", stamp(boot.Add(2*time.Minute+4*time.Second))),
		fmt.Sprintf("%s: %%SEC_LOGIN-5-LOGIN_SUCCESS: Login Success [user: admin] [Source: 10.10.99.21] [localport: 22]", stamp(s.Add(-4*time.Minute))),
		fmt.Sprintf("%s: %%SYS-5-CONFIG_I: Configured from console by admin on vty0 (10.10.99.21)", stamp(s.Add(-time.Second))),
		fmt.Sprintf("%s: %%LINK-5-CHANGED: Interface GigabitEthernet2, changed state to administratively down", stamp(s)),
		fmt.Sprintf("%s: %%LINEPROTO-5-UPDOWN: Line protocol on Interface GigabitEthernet2, changed state to down", stamp(s.Add(time.Second))),
		fmt.Sprintf("%s: %%SEC_LOGIN-5-LOGOUT: User admin has exited tty session 2(10.10.99.21)", stamp(s.Add(3*time.Minute))),
	}
	return append(lines, r.extraLog...)
}

// normalize expands IOS short forms ("sh ip int br", "ena", "conf t") of
// the commands the router knows; other words are left as they are.
func normalize(cmd string) string {
	words := strings.Fields(cmd)
	cands := commands
	for i, w := range words {
		var next [][]string
		full := ""
		for _, c := range cands {
			if i < len(c) && strings.HasPrefix(c[i], strings.ToLower(w)) {
				next = append(next, c)
				if full == "" || full == c[i] {
					full = c[i]
				} else {
					full = "?"
				}
			}
		}
		if len(next) == 0 || full == "?" {
			break
		}
		words[i] = full
		cands = next
	}
	return strings.Join(words, " ")
}

var commands = [][]string{
	{"enable"}, {"disable"}, {"configure", "terminal"}, {"terminal", "length"}, {"write", "memory"},
	{"show", "version"}, {"show", "clock"}, {"show", "running-config"}, {"show", "tech-support"}, {"show", "file", "systems"},
	{"show", "ip", "interface", "brief"}, {"show", "interfaces", "description"}, {"show", "interfaces"},
	{"show", "logging"}, {"show", "ip", "route"}, {"show", "ip", "bgp", "summary"}, {"show", "ip", "bgp", "neighbors"},
	{"show", "cdp", "neighbors"},
}

// filter applies "| include", "| exclude", "| begin" and "| section" to
// the output of a command.
func filter(out, how string) (string, bool) {
	f := strings.Fields(how)
	if len(f) < 2 {
		return "", false
	}
	pat := strings.Join(f[1:], " ")
	re, err := regexp.Compile(pat)
	if err != nil {
		return "", false
	}
	lines := strings.SplitAfter(out, "\n")
	var b strings.Builder
	kw := strings.ToLower(f[0])
	switch {
	case strings.HasPrefix("include", kw):
		for _, l := range lines {
			if re.MatchString(l) {
				b.WriteString(l)
			}
		}
	case strings.HasPrefix("exclude", kw) && len(kw) >= 2:
		for _, l := range lines {
			if !re.MatchString(l) {
				b.WriteString(l)
			}
		}
	case strings.HasPrefix("begin", kw):
		on := false
		for _, l := range lines {
			on = on || re.MatchString(l)
			if on {
				b.WriteString(l)
			}
		}
	case strings.HasPrefix("section", kw) && len(kw) >= 2:
		on := false
		for _, l := range lines {
			top := l != "" && l[0] != ' '
			if top {
				on = re.MatchString(l)
			}
			if on && strings.TrimSpace(l) != "" {
				b.WriteString(l)
			}
		}
	default:
		return "", false
	}
	return b.String(), true
}

func gi2Status() (status, proto string) {
	if rtr.up() {
		return "up", "up"
	}
	return "administratively down", "down"
}

func showIPIntBrief(w io.Writer) {
	st, pr := gi2Status()
	io.WriteString(w, "Interface              IP-Address      OK? Method Status                Protocol\r\n")
	io.WriteString(w, "GigabitEthernet1       10.0.0.1        YES NVRAM  up                    up      \r\n")
	fmt.Fprintf(w, "GigabitEthernet2       192.0.2.1       YES NVRAM  %-21s %-8s\r\n", st, pr)
	io.WriteString(w, "Loopback0              10.255.0.1      YES NVRAM  up                    up      \r\n")
}

func showIntDescription(w io.Writer) {
	st := "up"
	if !rtr.up() {
		st = "admin down"
	}
	_, pr := gi2Status()
	io.WriteString(w, "Interface                      Status         Protocol Description\r\n")
	io.WriteString(w, "Gi1                            up             up       To dc1-fw-01 inside\r\n")
	fmt.Fprintf(w, "Gi2                            %-14s %-8s To dc1-core-02 Gi2\r\n", st, pr)
	io.WriteString(w, "Lo0                            up             up       Router ID, iBGP\r\n")
}

func showInterfaces(w io.Writer, name string) bool {
	list := []string{"GigabitEthernet1", "GigabitEthernet2", "Loopback0"}
	if name != "" {
		n := iface(name)
		if n == "" {
			return false
		}
		list = []string{n}
	}
	for _, n := range list {
		switch n {
		case "Loopback0":
			io.WriteString(w, "Loopback0 is up, line protocol is up \r\n  Hardware is Loopback\r\n  Description: Router ID, iBGP\r\n  Internet address is 10.255.0.1/32\r\n"+
				"  MTU 1514 bytes, BW 8000000 Kbit/sec, DLY 5000 usec, \r\n     reliability 255/255, txload 1/255, rxload 1/255\r\n  Encapsulation LOOPBACK, loopback not set\r\n")
		default:
			up, mac, ip, desc, last := true, "5254.0019.a2c1", "10.0.0.1/24", "To dc1-fw-01 inside", "00:00:01"
			in, inb, out, outb := 48211904, 31873620544, 46900127, 29101833710
			if n == "GigabitEthernet2" {
				up, mac, ip, desc = rtr.up(), "5254.0019.a2c2", "192.0.2.1/24", "To dc1-core-02 Gi2"
				in, inb, out, outb = 1840211, 1288514990, 1795526, 1101327718
				if !up {
					rtr.mu.Lock()
					last = ago(time.Since(rtr.shutAt))
					rtr.mu.Unlock()
				}
			}
			state := "up, line protocol is up"
			if !up {
				state = "administratively down, line protocol is down"
			}
			rate := "1834000 bits/sec, 312 packets/sec"
			if !up {
				rate = "0 bits/sec, 0 packets/sec"
			}
			fmt.Fprintf(w, "%s is %s \r\n  Hardware is vNIC, address is %s (bia %s)\r\n  Description: %s\r\n  Internet address is %s\r\n", n, state, mac, mac, desc, ip)
			io.WriteString(w, "  MTU 1500 bytes, BW 1000000 Kbit/sec, DLY 10 usec, \r\n     reliability 255/255, txload 1/255, rxload 1/255\r\n  Encapsulation ARPA, loopback not set\r\n  Keepalive set (10 sec)\r\n"+
				"  Full Duplex, 1000Mbps, link type is auto, media type is Virtual\r\n  ARP type: ARPA, ARP Timeout 04:00:00\r\n")
			fmt.Fprintf(w, "  Last input %s, output %s, output hang never\r\n  Last clearing of \"show interface\" counters never\r\n", last, last)
			io.WriteString(w, "  Input queue: 0/375/0/0 (size/max/drops/flushes); Total output drops: 0\r\n")
			fmt.Fprintf(w, "  5 minute input rate %s\r\n  5 minute output rate %s\r\n", rate, rate)
			fmt.Fprintf(w, "     %d packets input, %d bytes, 0 no buffer\r\n     0 input errors, 0 CRC, 0 frame, 0 overrun, 0 ignored\r\n", in, inb)
			fmt.Fprintf(w, "     %d packets output, %d bytes, 0 underruns\r\n     0 output errors, 0 collisions, 0 interface resets\r\n", out, outb)
		}
	}
	return true
}

// ago is a time span as IOS shows it (2d03h, 01:12:09).
func ago(d time.Duration) string {
	if d >= 24*time.Hour {
		return fmt.Sprintf("%dd%02dh", int(d.Hours())/24, int(d.Hours())%24)
	}
	return fmt.Sprintf("%02d:%02d:%02d", int(d.Hours()), int(d.Minutes())%60, int(d.Seconds())%60)
}

func showLogging(w io.Writer) {
	lines := rtr.logLines()
	io.WriteString(w, "Syslog logging: enabled (0 messages dropped, 0 messages rate-limited, 0 flushes, 0 overruns, xml disabled, filtering disabled)\r\n\r\n")
	io.WriteString(w, "    Console logging: disabled\r\n    Monitor logging: level debugging, 0 messages logged, xml disabled,\r\n                     filtering disabled\r\n")
	fmt.Fprintf(w, "    Buffer logging:  level debugging, %d messages logged, xml disabled,\r\n                     filtering disabled\r\n", len(lines))
	io.WriteString(w, "    Trap logging: level informational, 31 message lines logged\r\n        Logging to 10.10.99.50  (udp port 514, audit disabled,\r\n              link up),\r\n\r\nLog Buffer (102400 bytes):\r\n\r\n")
	for _, l := range lines {
		fmt.Fprintf(w, "%s\r\n", l)
	}
}

func showBGPNeighbors(w io.Writer, which string) bool {
	all := []struct {
		ip, port             string
		rcvd, sent, upd, upr int
	}{{"10.255.0.2", "32614", 48211, 48190, 212, 245}, {"10.255.0.3", "41977", 48201, 48188, 209, 236}}
	found := false
	for _, n := range all {
		if which != "" && which != n.ip {
			continue
		}
		found = true
		fmt.Fprintf(w, "BGP neighbor is %s,  remote AS 65000, internal link\r\n  BGP version 4, remote router ID %s\r\n  BGP state = Established, up for 4w2d\r\n", n.ip, n.ip)
		io.WriteString(w, "  Last read 00:00:21, last write 00:00:08, hold time is 180, keepalive interval is 60 seconds\r\n  Message statistics:\r\n    InQ depth is 0\r\n    OutQ depth is 0\r\n\r\n                         Sent       Rcvd\r\n")
		fmt.Fprintf(w, "    Opens:                  1          1\r\n    Updates:            %5d      %5d\r\n    Keepalives:         %5d      %5d\r\n    Total:              %5d      %5d\r\n", n.upd, n.upr, n.sent-n.upd-1, n.rcvd-n.upr-1, n.sent, n.rcvd)
		io.WriteString(w, "  For address family: IPv4 Unicast\r\n  Session: "+n.ip+"\r\n  BGP table version 9921, neighbor version 9921/0\r\n")
		fmt.Fprintf(w, "  Connection state is ESTAB, I/O status: 1, unread input bytes: 0\r\n  Local host: 10.255.0.1, Local port: 179\r\n  Foreign host: %s, Foreign port: %s\r\n\r\n", n.ip, n.port)
	}
	return found
}

func showIPRoute(w io.Writer) {
	io.WriteString(w, "Codes: L - local, C - connected, S - static, O - OSPF, B - BGP\r\n\r\nGateway of last resort is 10.0.0.254 to network 0.0.0.0\r\n\r\n")
	io.WriteString(w, "S*    0.0.0.0/0 [1/0] via 10.0.0.254\r\n      10.0.0.0/8 is variably subnetted, 6 subnets, 3 masks\r\n")
	io.WriteString(w, "C        10.0.0.0/24 is directly connected, GigabitEthernet1\r\nL        10.0.0.1/32 is directly connected, GigabitEthernet1\r\n")
	io.WriteString(w, "B        10.40.0.0/16 [200/0] via 10.255.0.2, 4w2d\r\nC        10.255.0.1/32 is directly connected, Loopback0\r\n")
	io.WriteString(w, "O        10.255.0.2/32 [110/2] via 10.0.0.2, 4w2d, GigabitEthernet1\r\nO        10.255.0.3/32 [110/2] via 10.0.0.3, 4w2d, GigabitEthernet1\r\n")
	if rtr.up() {
		io.WriteString(w, "      192.0.2.0/24 is variably subnetted, 2 subnets, 2 masks\r\nC        192.0.2.0/24 is directly connected, GigabitEthernet2\r\nL        192.0.2.1/32 is directly connected, GigabitEthernet2\r\n")
	}
}

func showCDP(w io.Writer) {
	io.WriteString(w, "Capability Codes: R - Router, T - Trans Bridge, B - Source Route Bridge\r\n                  S - Switch, H - Host, I - IGMP, r - Repeater, P - Phone\r\n\r\n")
	io.WriteString(w, "Device ID        Local Intrfce     Holdtme    Capability  Platform  Port ID\r\n")
	io.WriteString(w, "dc1-fw-01        Gig 1             142              R    C8000V    Gig 2\r\n")
	if rtr.up() {
		io.WriteString(w, "dc1-core-02      Gig 2             168              R    C8000V    Gig 2\r\n")
	}
}

// runningConfig is the configuration. The secrets are made up (so the log
// masking can be seen) but look like real ones.
func runningConfig(w io.Writer, host string) {
	shut := " shutdown\r\n"
	if rtr.up() {
		shut = ""
	}
	fmt.Fprintf(w, "Building configuration...\r\n\r\nCurrent configuration : 1873 bytes\r\n!\r\nversion 17.12\r\nhostname %s\r\n!\r\n", host)
	io.WriteString(w, "enable secret 9 $9$Lq4XHG7cTn0JZE$0vRQ1kJb6wXfYH2rKc3qUeP8mD5sNzAtV7hLgCyBi4o\r\n"+
		"username admin privilege 15 secret 9 $9$x2Fh8RmLs0QpWk$9TzGc4vN1bYdQe7sKj3mXa6PuH5wRf2LnE8oViCtBy0\r\n!\r\n"+
		"interface Loopback0\r\n description Router ID, iBGP\r\n ip address 10.255.0.1 255.255.255.255\r\n!\r\n"+
		"interface GigabitEthernet1\r\n description To dc1-fw-01 inside\r\n ip address 10.0.0.1 255.255.255.0\r\n ip ospf message-digest-key 1 md5 7 0822455D0A16\r\n!\r\n"+
		"interface GigabitEthernet2\r\n description To dc1-core-02 Gi2\r\n ip address 192.0.2.1 255.255.255.0\r\n"+shut+"!\r\n"+
		"router ospf 1\r\n router-id 10.255.0.1\r\n network 10.0.0.0 0.0.0.255 area 0\r\n network 10.255.0.1 0.0.0.0 area 0\r\n!\r\n"+
		"router bgp 65000\r\n bgp router-id 10.255.0.1\r\n neighbor 10.255.0.2 remote-as 65000\r\n neighbor 10.255.0.2 update-source Loopback0\r\n neighbor 10.255.0.2 password 7 045802150C2E\r\n!\r\n"+
		"ip route 0.0.0.0 0.0.0.0 10.0.0.254\r\n!\r\n"+
		"snmp-server community Xr7-mon-2026 RO\r\ntacacs-server key 7 0822455D0A16\r\n!\r\nline vty 0 4\r\n transport input ssh\r\n!\r\nend\r\n\r\n")
}

// norm is a command line with its words expanded; a pipe and what follows
// stay as typed.
func norm(line string) string {
	line = strings.TrimSpace(line)
	if i := strings.Index(line, "|"); i > 0 {
		return normalize(line[:i]) + " " + strings.TrimSpace(line[i:])
	}
	return normalize(line)
}

// configure is configuration mode: interfaces can be shut down and brought
// up, "do" runs an exec command, end or Ctrl+Z goes back. It reports false
// when the session closed.
func configure(rw io.ReadWriter, r *bufio.Reader, host string, fs *fakedevice.FS, length int) bool {
	io.WriteString(rw, "Enter configuration commands, one per line.  End with CNTL/Z.\r\n")
	in := "" // the interface being configured
	changed := false
	defer func() {
		if changed {
			rtr.configured()
		}
	}()
	bad := func() { io.WriteString(rw, "% Invalid input detected at '^' marker.\r\n\r\n") }
	for {
		mode := "config"
		if in != "" {
			mode = "config-if"
		}
		fmt.Fprintf(rw, "%s(%s)#", host, mode)
		line, err := readLine(r, rw, true)
		if err != nil {
			return false
		}
		cmd := strings.TrimSpace(line)
		f := strings.Fields(strings.ToLower(cmd))
		word := func(i int, full string) bool { return len(f) > i && strings.HasPrefix(full, f[i]) }
		switch {
		case cmd == "" || strings.HasPrefix(cmd, "!"):
		case cmd == "\x1a" || word(0, "end") && len(f) == 1:
			return true
		case word(0, "exit") && len(f) == 1:
			if in == "" {
				return true
			}
			in = ""
		case word(0, "do") && len(f) > 1:
			rest := strings.TrimSpace(cmd[strings.Index(cmd, " "):])
			if !runPaged(rw, r, norm(rest), host, true, fs, length) {
				bad()
			}
		case word(0, "interface") && len(f) > 1:
			name := iface(strings.Join(f[1:], ""))
			if name == "" {
				bad()
				continue
			}
			in = name
		case in != "" && word(0, "shutdown") && len(f) == 1:
			changed = true
			if in == "GigabitEthernet2" {
				rtr.setGi2(false)
			}
		case in != "" && word(0, "no") && word(1, "shutdown") && len(f) == 2:
			changed = true
			if in == "GigabitEthernet2" {
				rtr.setGi2(true)
			}
		case in != "" && (word(0, "description") || word(0, "ip") || word(0, "no")) && len(f) > 1:
			changed = true // taken, not kept
		default:
			bad()
		}
	}
}

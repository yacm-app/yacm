// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package core

import (
	"regexp"
	"slices"
	"strings"
)

// readOnly says whether a session with "Show commands only" access takes a
// command without asking: show, display and get commands, ping and
// traceroute, paging settings, and commands that only read on Linux, macOS
// and Windows. Commands joined with ";" or on several lines must each be
// one of these, pipes go only to output filters, and redirection,
// substitution, "&&" and "||" are refused. Arguments are checked with
// quotes removed, so a quoted option counts as that option.
func readOnly(cmd string) bool {
	n := 0
	for _, line := range strings.Split(cmd, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		// An open quote or a trailing ^ (cmd.exe) carries the line on
		// into the next one.
		if unsafeShell.MatchString(line) || strings.HasSuffix(line, "^") ||
			strings.Count(line, `"`)%2 != 0 || strings.Count(line, "'")%2 != 0 {
			return false
		}
		for _, part := range strings.Split(line, ";") {
			if strings.TrimSpace(part) == "" {
				continue
			}
			if !readOnlyPart(part) {
				return false
			}
			n++
		}
	}
	return n > 0
}

// unsafeShell: background and chaining, redirection, substitution,
// escapes, subshells and script blocks, history expansion.
var unsafeShell = regexp.MustCompile("[&<>`$\\\\(){}]|\\|\\||![^\\s=]")

func readOnlyPart(part string) bool {
	segs := strings.Split(part, "|")
	w := words(segs[0])
	if len(w) == 0 {
		return false
	}
	name := strings.ToLower(w[0])
	rule, ok := readOnlyCommands[name]
	if !ok && strings.HasPrefix(name, "get-") { // PowerShell
		rule, ok = anyArgs, true
	}
	if !ok || !rule(w[1:]) {
		return false
	}
	// systemd tools start a pager on a terminal, which would take the
	// next command as keys.
	if slices.Contains(systemdTools, name) && len(segs) == 1 && !slices.Contains(w, "--no-pager") {
		return false
	}
	for _, s := range segs[1:] {
		f := words(s)
		if len(f) == 0 {
			return false
		}
		rule, ok := outputFilters[strings.ToLower(f[0])]
		if !ok || !rule(f[1:]) {
			return false
		}
	}
	return true
}

// words splits a command into words with the quotes removed: the words a
// shell passes on, or more when a quoted word holds spaces.
func words(s string) []string {
	return strings.Fields(strings.NewReplacer(`"`, "", "'", "").Replace(s))
}

// An argRule checks the arguments of a command.
type argRule func(args []string) bool

func anyArgs([]string) bool { return true }

func someArgs(a []string) bool { return len(a) > 0 }

// noFlags takes words that do not start with "-".
func noFlags(a []string) bool {
	for _, w := range a {
		if strings.HasPrefix(w, "-") {
			return false
		}
	}
	return true
}

// firstWord takes commands whose first argument is one of these.
func firstWord(first ...string) argRule {
	return func(a []string) bool {
		return len(a) > 0 && slices.Contains(first, strings.ToLower(a[0]))
	}
}

// optRule takes flags made of the letters in short ("-tn"), long flags and
// Windows switches in long ("--all", "--key=2", "/all"), and other words
// that word accepts (nil: none).
func optRule(short, long string, word func(string) bool) argRule {
	longs := strings.Fields(long)
	return func(args []string) bool {
		for _, a := range args {
			switch {
			case strings.HasPrefix(a, "--"):
				name, _, _ := strings.Cut(a, "=")
				if !slices.Contains(longs, name) {
					return false
				}
			case strings.HasPrefix(a, "/"):
				if !slices.Contains(longs, strings.ToLower(a)) {
					return false
				}
			case strings.HasPrefix(a, "-") && len(a) > 1:
				for _, c := range a[1:] {
					if !strings.ContainsRune(short, c) {
						return false
					}
				}
			default:
				if word == nil || !word(a) {
					return false
				}
			}
		}
		return true
	}
}

func anyWord(string) bool { return true }

// deviceShow is "sh" or "sho" on a network device. On a Unix host sh is a
// shell, so the first word must be a keyword, not an option or a file.
func deviceShow(a []string) bool {
	return len(a) > 0 && keyword.MatchString(a[0])
}

var keyword = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]*$`)

// ifconfig shows one interface or all; more words change them.
func ifconfig(a []string) bool {
	n := 0
	return optRule("asvl", "", func(string) bool { n++; return n == 1 })(a)
}

// top runs only in batch mode (-b; -l on macOS): interactive top takes the
// next command as keys (k kills a process).
func top(a []string) bool {
	for _, w := range a {
		if !strings.HasPrefix(w, "-") || strings.HasPrefix(w, "--") {
			continue
		}
		for _, c := range w[1:] {
			if c == 'b' || c == 'l' {
				return true
			}
			if strings.ContainsRune("dnopuUwEe", c) { // the rest is a value
				break
			}
		}
	}
	return false
}

// systemdTools page their output on a terminal unless told not to.
var systemdTools = []string{"resolvectl"}

var readOnlyCommands = map[string]argRule{
	// Network devices.
	"show": anyArgs, "sh": deviceShow, "sho": deviceShow,
	"display": noFlags, "dis": noFlags, "disp": noFlags,
	"get": anyArgs, "more": someArgs,
	"ping": anyArgs, "traceroute": anyArgs, "tracert": anyArgs, "trace": anyArgs, "mtr": anyArgs,
	"terminal":      firstWord("length", "width", "pager"),
	"screen-length": firstWord("0", "disable"),
	"set": func(a []string) bool {
		return len(a) > 1 && strings.EqualFold(a[0], "cli") &&
			slices.Contains([]string{"screen-length", "screen-width", "pager"}, strings.ToLower(a[1]))
	},

	// Linux and macOS.
	"who": anyArgs, "whoami": anyArgs, "uptime": anyArgs, "uname": anyArgs,
	"df": anyArgs, "free": anyArgs, "nproc": anyArgs, "lscpu": anyArgs, "lsblk": anyArgs,
	"ps": anyArgs, "pstree": anyArgs, "netstat": anyArgs,
	"nslookup": anyArgs, "dig": anyArgs, "host": anyArgs, "dir": anyArgs,
	"top":      top,
	"hostname": optRule("fsdiIAay", "--fqdn --long --short --domain --ip-address --all-ip-addresses --all-fqdns --alias --yp --nis", nil),
	"date": optRule("uRI", "--utc --universal --rfc-email --iso-8601 --rfc-3339 /t", func(w string) bool {
		return strings.HasPrefix(w, "+") // a format; other words set the clock
	}),
	"ip":       ipShow,
	"ifconfig": ifconfig,
	"arp":      optRule("anveigNH", "--all --numeric --verbose --device --hw-type", anyWord),
	"ss": optRule("atulnpemoisx46wHOrSd0EAf",
		"--all --listening --tcp --udp --numeric --processes --extended --memory --options --info --summary --ipv4 --ipv6 --unix --raw --no-header --oneline --resolve --sctp --dccp --packet --events --query --family",
		anyWord),
	"sensors": optRule("Aujf", "--no-adapter --fahrenheit --bus-list", anyWord),
	"resolvectl": func(a []string) bool {
		return len(a) == 0 || slices.Contains([]string{"status", "statistics", "query"}, a[0])
	},

	// Windows (cmd.exe and PowerShell; Get-… cmdlets in readOnlyPart).
	"ipconfig":   optRule("", "/all /displaydns /allcompartments /?", nil),
	"route":      optRule("nev46", "/?", func(w string) bool { return strings.EqualFold(w, "print") }),
	"systeminfo": anyArgs, "tasklist": anyArgs, "ver": anyArgs, "getmac": anyArgs, "pathping": anyArgs,
	"test-connection": anyArgs, "test-netconnection": anyArgs, "resolve-dnsname": anyArgs,
}

// ipShow is ip with options, then an object that is only shown: ip -br a,
// ip -6 route show default, ip route get 1.1.1.1.
func ipShow(a []string) bool {
	i := 0
	for i < len(a) && strings.HasPrefix(a[i], "-") {
		if !slices.Contains(ipOptions, strings.TrimLeft(a[i], "-")) {
			return false
		}
		i++
	}
	if i == len(a) {
		return false
	}
	obj := strings.ToLower(a[i])
	if !slices.ContainsFunc([]string{"address", "route", "link", "neighbor", "neighbour", "rule"}, func(o string) bool {
		return strings.HasPrefix(o, obj)
	}) {
		return false
	}
	return i+1 == len(a) || slices.Contains([]string{"show", "list", "lst", "ls", "get"}, strings.ToLower(a[i+1]))
}

// ipOptions are the options of ip that only change the output.
var ipOptions = []string{"4", "6", "0", "br", "brief", "s", "stats", "statistics", "d", "details",
	"j", "json", "p", "pretty", "c", "color", "o", "oneline", "h", "human", "r", "resolve", "a", "all"}

var outputFilters = map[string]argRule{
	// Network devices.
	"include": anyArgs, "inc": anyArgs, "i": anyArgs, "exclude": anyArgs, "exc": anyArgs, "e": anyArgs,
	"begin": anyArgs, "b": anyArgs, "section": anyArgs, "sec": anyArgs, "s": anyArgs,
	"count": anyArgs, "match": anyArgs, "except": anyArgs, "no-more": anyArgs, "json": anyArgs, "last": anyArgs,
	"display": noFlags, // Junos; ImageMagick's display writes files with options
	"find":    noFlags, // Junos and Windows; not Unix find with -delete or -exec

	// Unix.
	"grep": anyArgs, "head": anyArgs, "tail": anyArgs, "wc": anyArgs, "cut": anyArgs,
	"sort": sortFilter, "uniq": uniqFilter,

	// Windows.
	"findstr": anyArgs, "select-string": anyArgs, "sls": anyArgs,
	"select-object": anyArgs, "select": anyArgs, "where-object": anyArgs, "where": anyArgs,
	"sort-object": anyArgs, "measure-object": anyArgs, "measure": anyArgs, "out-string": anyArgs,
	"format-table": anyArgs, "ft": anyArgs, "format-list": anyArgs, "fl": anyArgs, "format-wide": anyArgs, "fw": anyArgs,
}

// sortFilter refuses sort -o and sort /o (cmd.exe), which write a file,
// and --compress-program.
func sortFilter(a []string) bool {
	for _, w := range a {
		if strings.HasPrefix(strings.ToLower(w), "/o") {
			return false
		}
		if strings.HasPrefix(w, "--") {
			if strings.HasPrefix(w, "--o") || strings.HasPrefix(w, "--c") {
				return false
			}
			continue
		}
		if !strings.HasPrefix(w, "-") {
			continue
		}
		for _, c := range w[1:] {
			if c == 'o' {
				return false
			}
			if strings.ContainsRune("ktST", c) { // the rest is a value
				break
			}
		}
	}
	return true
}

// uniqFilter takes options only: uniq IN OUT writes OUT.
func uniqFilter(a []string) bool {
	for i := 0; i < len(a); i++ {
		w := a[i]
		if !strings.HasPrefix(w, "-") || w == "-" {
			return false
		}
		if slices.Contains([]string{"-f", "-s", "-w", "--skip-fields", "--skip-chars", "--check-chars"}, w) {
			if i+1 == len(a) || strings.Trim(a[i+1], "0123456789") != "" {
				return false
			}
			i++
		}
	}
	return true
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package fileserver

import (
	"bufio"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"net"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// FTP is a small FTP server for older devices that know only copy ftp:
// (some switches, UPS cards, old IOS). Like the SCP server it has one
// generated login and reaches only the shared folder; unlike it, FTP sends
// the password and the files in clear text, so it is meant for a lab or a
// management network, and the UI says so.
//
// It knows what devices use: USER/PASS, PWD, CWD/CDUP, TYPE, PASV and EPSV
// (passive), PORT and EPRT (active, only back to the device itself, so
// nobody can use it to reach a third computer), LIST/NLST, RETR, STOR (when
// uploads are on), SIZE, MDTM, NOOP and QUIT.
type FTP struct {
	cfg Config
	ln  net.Listener

	mu     sync.Mutex
	conns  map[net.Conn]bool
	closed bool
}

const ftpIdle = 5 * time.Minute

func startFTP(cfg Config) (*FTP, error) {
	if _, _, err := parsePassivePorts(cfg.PassivePorts); err != nil {
		return nil, err
	}
	ln, err := listenTCP(net.JoinHostPort(cfg.Bind, strconv.Itoa(cfg.Port)), cfg.Port)
	if err != nil {
		return nil, listenError(err, cfg.Port)
	}
	s := &FTP{cfg: cfg, ln: ln, conns: map[net.Conn]bool{}}
	go s.serve()
	return s, nil
}

// Port is the control port.
func (s *FTP) Port() int { return s.ln.Addr().(*net.TCPAddr).Port }

// Close stops the server and drops the devices logged in.
func (s *FTP) Close() error {
	s.mu.Lock()
	s.closed = true
	for c := range s.conns {
		_ = c.Close()
	}
	s.mu.Unlock()
	return s.ln.Close()
}

func (s *FTP) serve() {
	for {
		c, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			_ = c.Close()
			return
		}
		s.conns[c] = true
		s.mu.Unlock()
		go func() {
			defer func() {
				s.mu.Lock()
				delete(s.conns, c)
				s.mu.Unlock()
				_ = c.Close()
			}()
			s.session(c)
		}()
	}
}

// parsePassivePorts reads "50000-50100" (empty: any free port).
func parsePassivePorts(v string) (int, int, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, 0, nil
	}
	lo, hi, ok := strings.Cut(v, "-")
	if !ok {
		hi = lo
	}
	a, err1 := strconv.Atoi(strings.TrimSpace(lo))
	b, err2 := strconv.Atoi(strings.TrimSpace(hi))
	if err1 != nil || err2 != nil || a < 1024 || b > 65535 || a > b {
		return 0, 0, fmt.Errorf("passive ports %q: give a range above 1023, like 50000-50100", v)
	}
	return a, b, nil
}

type ftpConn struct {
	s      *FTP
	c      net.Conn
	r      *bufio.Reader
	remote string // the device's IP
	user   string
	in     bool   // logged in
	cwd    string // "/" = the shared folder
	pasv   net.Listener
	active string // PORT/EPRT address
}

func (f *ftpConn) reply(code int, msg string) {
	_ = f.c.SetWriteDeadline(time.Now().Add(30 * time.Second))
	fmt.Fprintf(f.c, "%d %s\r\n", code, msg)
}

func (s *FTP) session(c net.Conn) {
	remote, _, _ := net.SplitHostPort(c.RemoteAddr().String())
	f := &ftpConn{s: s, c: c, r: bufio.NewReaderSize(c, 1024), remote: remote, cwd: "/"}
	defer f.closeData()
	if !s.cfg.allowed(net.ParseIP(remote)) {
		s.cfg.emit(Event{Kind: "ftp", Remote: remote, State: "error", Error: "refused: address not allowed"})
		f.reply(421, "Not allowed from this address.")
		return
	}
	f.reply(220, "YACM FTP server ready.")
	failures := 0
	for {
		_ = c.SetReadDeadline(time.Now().Add(ftpIdle))
		line, err := f.r.ReadString('\n')
		if err != nil {
			return
		}
		if len(line) > 1024 {
			f.reply(500, "Line too long.")
			return
		}
		cmd, arg, _ := strings.Cut(strings.TrimRight(line, "\r\n"), " ")
		cmd = strings.ToUpper(cmd)
		if !f.in {
			switch cmd {
			case "USER":
				f.user = arg
				f.reply(331, "Password, please.")
				continue
			case "PASS":
				okUser := subtle.ConstantTimeCompare([]byte(f.user), []byte(s.cfg.User)) == 1
				okPass := subtle.ConstantTimeCompare([]byte(arg), []byte(s.cfg.Password)) == 1
				if okUser && okPass {
					f.in = true
					f.reply(230, "Logged in.")
					continue
				}
				failures++
				s.cfg.emit(Event{Kind: "ftp", Remote: remote, State: "error", Error: "wrong user name or password"})
				time.Sleep(time.Duration(failures) * time.Second)
				f.reply(530, "Login incorrect.")
				if failures >= 3 {
					return
				}
				continue
			case "QUIT":
				f.reply(221, "Bye.")
				return
			case "AUTH":
				f.reply(502, "No TLS here.")
				continue
			case "FEAT", "SYST", "OPTS", "NOOP":
			default:
				f.reply(530, "Log in first.")
				continue
			}
		}
		if f.command(cmd, arg) {
			return
		}
	}
}

// command runs one command; true ends the session.
func (f *ftpConn) command(cmd, arg string) bool {
	cfg := &f.s.cfg
	switch cmd {
	case "SYST":
		f.reply(215, "UNIX Type: L8")
	case "FEAT":
		f.reply(211, "-Features:\r\n EPSV\r\n EPRT\r\n SIZE\r\n MDTM\r\n UTF8\r\n211 End")
	case "OPTS":
		f.reply(200, "OK.")
	case "NOOP", "ALLO", "MODE", "STRU":
		f.reply(200, "OK.")
	case "TYPE":
		f.reply(200, "Type set.") // files are sent as they are, always
	case "PWD", "XPWD":
		f.reply(257, strconv.Quote(f.cwd)+" is the current folder.")
	case "CWD", "XCWD":
		f.cwdTo(arg)
	case "CDUP", "XCUP":
		f.cwdTo("..")
	case "PASV", "EPSV":
		f.passive(cmd == "EPSV")
	case "PORT", "EPRT":
		f.port(cmd, arg)
	case "LIST", "NLST":
		f.list(cmd == "NLST", arg)
	case "RETR":
		f.retr(arg)
	case "STOR":
		f.stor(arg)
	case "SIZE", "MDTM":
		full, err := resolve(cfg.Folder, f.abs(arg), false)
		if err != nil {
			f.reply(550, "No such file.")
			break
		}
		st, err := cfg.files.Stat(full)
		if err != nil || st.IsDir() {
			f.reply(550, "No such file.")
			break
		}
		if cmd == "SIZE" {
			f.reply(213, strconv.FormatInt(st.Size(), 10))
		} else {
			f.reply(213, st.ModTime().UTC().Format("20060102150405"))
		}
	case "ABOR":
		f.closeData()
		f.reply(226, "Aborted.")
	case "USER", "PASS":
		f.reply(503, "Already logged in.")
	case "QUIT":
		f.reply(221, "Bye.")
		return true
	case "DELE", "RMD", "MKD", "XMKD", "RNFR", "RNTO", "SITE", "APPE", "REST":
		f.reply(502, "Not offered here.")
	default:
		f.reply(502, "Unknown command.")
	}
	return false
}

// abs turns a path from the device into one inside the shared folder.
func (f *ftpConn) abs(p string) string {
	p = strings.ReplaceAll(p, `\`, "/")
	if !strings.HasPrefix(p, "/") {
		p = path.Join(f.cwd, p)
	}
	return path.Clean("/" + p)
}

// local is the path in the shared folder of a file or folder; the folder
// (os.Root) refuses anything outside it when it is used.
func (f *ftpConn) local(p string) (string, error) {
	folder := f.s.cfg.Folder
	if p == "/" {
		return folder, nil
	}
	full, err := resolve(folder, p, false)
	if err != nil && strings.Contains(err.Error(), "not a file") {
		return filepath.Join(folder, filepath.FromSlash(p)), nil
	}
	return full, err
}

func (f *ftpConn) cwdTo(arg string) {
	p := f.abs(arg)
	full, err := f.local(p)
	if err != nil {
		f.reply(550, "No such folder.")
		return
	}
	if st, err := f.s.cfg.files.Stat(full); err != nil || !st.IsDir() {
		f.reply(550, "No such folder.")
		return
	}
	f.cwd = p
	f.reply(250, "Folder changed.")
}

func (f *ftpConn) closeData() {
	if f.pasv != nil {
		_ = f.pasv.Close()
		f.pasv = nil
	}
	f.active = ""
}

func (f *ftpConn) passive(extended bool) {
	f.closeData()
	local := f.c.LocalAddr().(*net.TCPAddr)
	ip4 := local.IP.To4()
	if !extended && ip4 == nil {
		f.reply(522, "Use EPSV over IPv6.")
		return
	}
	lo, hi, _ := parsePassivePorts(f.s.cfg.PassivePorts)
	var ln net.Listener
	var err error
	if lo == 0 {
		ln, err = net.Listen("tcp", net.JoinHostPort(local.IP.String(), "0"))
	} else {
		for p := lo; p <= hi; p++ {
			if ln, err = net.Listen("tcp", net.JoinHostPort(local.IP.String(), strconv.Itoa(p))); err == nil {
				break
			}
		}
	}
	if err != nil || ln == nil {
		f.reply(425, "No free port for the data connection.")
		return
	}
	f.pasv = ln
	port := ln.Addr().(*net.TCPAddr).Port
	if extended {
		f.reply(229, fmt.Sprintf("Entering extended passive mode (|||%d|).", port))
		return
	}
	f.reply(227, fmt.Sprintf("Entering passive mode (%d,%d,%d,%d,%d,%d).", ip4[0], ip4[1], ip4[2], ip4[3], port>>8, port&0xff))
}

func (f *ftpConn) port(cmd, arg string) {
	f.closeData()
	var host string
	var port int
	if cmd == "PORT" {
		p := strings.Split(arg, ",")
		if len(p) != 6 {
			f.reply(501, "Bad PORT.")
			return
		}
		n := make([]int, 6)
		for i, s := range p {
			v, err := strconv.Atoi(strings.TrimSpace(s))
			if err != nil || v < 0 || v > 255 {
				f.reply(501, "Bad PORT.")
				return
			}
			n[i] = v
		}
		host, port = fmt.Sprintf("%d.%d.%d.%d", n[0], n[1], n[2], n[3]), n[4]<<8|n[5]
	} else {
		// EPRT |1|10.0.0.1|5282| or |2|2001:db8::1|5282|
		if len(arg) < 7 {
			f.reply(501, "Bad EPRT.")
			return
		}
		p := strings.Split(arg[1:len(arg)-1], arg[:1])
		if len(p) != 3 {
			f.reply(501, "Bad EPRT.")
			return
		}
		v, err := strconv.Atoi(p[2])
		if err != nil {
			f.reply(501, "Bad EPRT.")
			return
		}
		host, port = p[1], v
	}
	// Data goes only back to the device: no bounce to a third computer.
	ip := net.ParseIP(host)
	if ip == nil || !ip.Equal(net.ParseIP(f.remote)) || port < 1024 || port > 65535 {
		f.reply(504, "The data connection must go back to your own address and a port above 1023.")
		return
	}
	f.active = net.JoinHostPort(host, strconv.Itoa(port))
	f.reply(200, "OK.")
}

// data opens the data connection set up by PASV/EPSV or PORT/EPRT.
func (f *ftpConn) data() (net.Conn, error) {
	defer f.closeData()
	switch {
	case f.pasv != nil:
		_ = f.pasv.(*net.TCPListener).SetDeadline(time.Now().Add(30 * time.Second))
		for {
			c, err := f.pasv.Accept()
			if err != nil {
				return nil, err
			}
			ip, _, _ := net.SplitHostPort(c.RemoteAddr().String())
			if net.ParseIP(ip).Equal(net.ParseIP(f.remote)) {
				return c, nil
			}
			_ = c.Close() // someone else: not the device
		}
	case f.active != "":
		return net.DialTimeout("tcp", f.active, 15*time.Second)
	}
	return nil, errors.New("use PASV or PORT first")
}

func (f *ftpConn) list(names bool, arg string) {
	cfg := &f.s.cfg
	// Options like "-la" are not paths.
	if strings.HasPrefix(arg, "-") {
		_, rest, _ := strings.Cut(arg, " ")
		arg = strings.TrimSpace(rest)
	}
	full, err := f.local(f.abs(arg))
	if err != nil {
		f.reply(550, "No such folder.")
		return
	}
	st, err := cfg.files.Stat(full)
	if err != nil {
		f.reply(550, "No such file or folder.")
		return
	}
	var lines []string
	line := func(name string, size int64, mod time.Time, dir bool) string {
		if names {
			return name
		}
		kind, perm := "-", "rw-r--r--"
		if dir {
			kind, perm = "d", "rwxr-xr-x"
		}
		when := mod.Format("Jan _2 15:04")
		if time.Since(mod) > 180*24*time.Hour {
			when = mod.Format("Jan _2  2006")
		}
		return fmt.Sprintf("%s%s 1 yacm yacm %12d %s %s", kind, perm, size, when, name)
	}
	if !st.IsDir() {
		lines = append(lines, line(st.Name(), st.Size(), st.ModTime(), false))
	} else {
		des, err := cfg.files.ReadDir(full)
		if err != nil {
			f.reply(550, "Cannot read the folder.")
			return
		}
		sort.Slice(des, func(i, j int) bool { return des[i].Name() < des[j].Name() })
		for _, d := range des {
			if strings.HasSuffix(d.Name(), ".part") {
				continue
			}
			fi, err := d.Info()
			if err != nil {
				continue
			}
			lines = append(lines, line(d.Name(), fi.Size(), fi.ModTime(), d.IsDir()))
		}
	}
	f.reply(150, "Here is the list.")
	dc, err := f.data()
	if err != nil {
		f.reply(425, "No data connection.")
		return
	}
	_ = dc.SetWriteDeadline(time.Now().Add(time.Minute))
	for _, l := range lines {
		fmt.Fprint(dc, l+"\r\n")
	}
	_ = dc.Close()
	f.reply(226, "Done.")
}

func (f *ftpConn) retr(arg string) {
	cfg := &f.s.cfg
	full, err := resolve(cfg.Folder, f.abs(arg), false)
	if err != nil {
		f.reply(550, "No such file.")
		return
	}
	st, err := cfg.files.Stat(full)
	if err != nil || st.IsDir() {
		f.reply(550, "No such file.")
		return
	}
	file, err := cfg.files.Open(full)
	if err != nil {
		f.reply(550, "Cannot read the file.")
		return
	}
	defer file.Close()
	ev := Event{Kind: "ftp", Remote: f.remote, File: displayName(cfg.Folder, full), Total: st.Size(), State: "start"}
	f.reply(150, fmt.Sprintf("Sending %s (%d bytes).", st.Name(), st.Size()))
	dc, err := f.data()
	if err != nil {
		f.reply(425, "No data connection.")
		return
	}
	cfg.emit(ev)
	pw := &progressWriter{w: dc, tick: func(n int64) {
		ev.Done, ev.State = n, "progress"
		cfg.emitProgress(ev)
		_ = dc.SetWriteDeadline(time.Now().Add(time.Minute))
	}}
	_ = dc.SetWriteDeadline(time.Now().Add(time.Minute))
	_, err = io.Copy(pw, file)
	cerr := dc.Close()
	if err == nil {
		err = cerr
	}
	ev.Done = pw.n
	if err != nil || pw.n < st.Size() {
		// The device ended the copy itself, as with TFTP and SCP: Cisco IOS
		// reads the start of the file first (size, image header) and closes
		// the data connection, or the user cancelled on the device. Not a
		// failure of YACM, unless the device stopped answering at all.
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			ev.State, ev.Error = "error", "the device stopped answering"
		} else {
			ev.State = "checked"
		}
		cfg.emit(ev)
		f.reply(426, "Transfer aborted.")
		return
	}
	ev.State = "done"
	cfg.emit(ev)
	f.reply(226, "Done.")
}

func (f *ftpConn) stor(arg string) {
	cfg := &f.s.cfg
	if !cfg.AllowUpload {
		f.reply(550, "Uploads are off on this server.")
		return
	}
	full, err := resolve(cfg.Folder, f.abs(arg), true)
	if err != nil {
		f.reply(553, "Not allowed: "+err.Error())
		return
	}
	if _, err := cfg.files.Stat(full); err == nil && !cfg.Overwrite {
		f.reply(553, "The file already exists.")
		return
	}
	limit, err := cfg.uploadLimit()
	if err != nil {
		f.reply(552, err.Error())
		return
	}
	tmp := full + ".part"
	file, err := cfg.files.Create(tmp)
	if err != nil {
		f.reply(553, "Cannot write here.")
		return
	}
	ev := Event{Kind: "ftp", Remote: f.remote, File: displayName(cfg.Folder, full), Upload: true, State: "start"}
	f.reply(150, "Ready for the file.")
	dc, err := f.data()
	if err != nil {
		_ = file.Close()
		_ = cfg.files.Remove(tmp)
		f.reply(425, "No data connection.")
		return
	}
	cfg.emit(ev)
	var body io.Reader = dc
	if limit > 0 {
		body = io.LimitReader(dc, limit+1)
	}
	pw := &progressWriter{w: file, tick: func(n int64) {
		ev.Done, ev.State = n, "progress"
		cfg.emitProgress(ev)
		_ = dc.SetReadDeadline(time.Now().Add(time.Minute))
	}}
	_ = dc.SetReadDeadline(time.Now().Add(time.Minute))
	_, err = io.Copy(pw, body)
	_ = dc.Close()
	cerr := file.Close()
	if err == nil {
		err = cerr
	}
	if err == nil && limit > 0 && pw.n > limit {
		err = tooLarge(limit)
	}
	if err == nil {
		_ = cfg.files.Remove(full)
		err = cfg.files.Rename(tmp, full)
	}
	ev.Done = pw.n
	if err != nil {
		_ = cfg.files.Remove(tmp)
		ev.State, ev.Error = "error", err.Error()
		cfg.emit(ev)
		f.reply(451, "Not saved: "+err.Error())
		return
	}
	ev.Total = pw.n
	ev.State = "done"
	cfg.emit(ev)
	f.reply(226, "Saved.")
}

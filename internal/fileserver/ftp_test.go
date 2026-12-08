// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

package fileserver

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"net/textproto"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// ftpClient is just enough of an FTP client to talk to the server the way
// a device does.
type ftpClient struct {
	t *testing.T
	c *textproto.Conn
}

func dialFTP(t *testing.T, port int) *ftpClient {
	t.Helper()
	c, err := textproto.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	f := &ftpClient{t: t, c: c}
	f.expect(220)
	return f
}

func (f *ftpClient) cmd(want int, format string, args ...any) string {
	f.t.Helper()
	id, err := f.c.Cmd(format, args...)
	if err != nil {
		f.t.Fatal(err)
	}
	f.c.StartResponse(id)
	defer f.c.EndResponse(id)
	code, msg, err := f.c.ReadResponse(want)
	if err != nil {
		f.t.Fatalf("%s: %d %s (%v)", fmt.Sprintf(format, args...), code, msg, err)
	}
	return msg
}

func (f *ftpClient) expect(want int) string {
	f.t.Helper()
	_, msg, err := f.c.ReadResponse(want)
	if err != nil {
		f.t.Fatalf("want %d: %v", want, err)
	}
	return msg
}

// pasv opens a passive data connection.
func (f *ftpClient) pasv() net.Conn {
	f.t.Helper()
	msg := f.cmd(229, "EPSV")
	i, j := strings.Index(msg, "|||"), strings.LastIndex(msg, "|")
	port, _ := strconv.Atoi(msg[i+3 : j])
	d, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		f.t.Fatal(err)
	}
	return d
}

func freeTCP(t *testing.T) int {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func TestFTPServer(t *testing.T) {
	m, ev, dir := newManager(t)
	body := data(300 << 10)
	if err := os.WriteFile(filepath.Join(dir, "ios.bin"), body, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "configs"), 0o755); err != nil {
		t.Fatal(err)
	}
	st, err := m.Start(Config{Kind: "ftp", Folder: dir, Bind: "127.0.0.1", Port: freeTCP(t), AllowUpload: true})
	if err != nil {
		t.Fatal(err)
	}
	if st.User != "yacm" || len(st.Password) < 12 {
		t.Fatalf("login: %+v", st)
	}

	// A wrong password is refused.
	bad := dialFTP(t, st.Port)
	bad.cmd(331, "USER yacm")
	bad.cmd(530, "PASS nope")
	bad.cmd(530, "PWD")

	f := dialFTP(t, st.Port)
	f.cmd(331, "USER %s", st.User)
	f.cmd(230, "PASS %s", st.Password)
	f.cmd(200, "TYPE I")
	if s := f.cmd(213, "SIZE ios.bin"); s != strconv.Itoa(len(body)) {
		t.Fatalf("SIZE %s", s)
	}

	// Download, as copy ftp://… flash: does.
	d := f.pasv()
	f.cmd(150, "RETR /ios.bin")
	got, _ := io.ReadAll(d)
	d.Close()
	f.expect(226)
	if !bytes.Equal(got, body) {
		t.Fatalf("got %d bytes", len(got))
	}
	if e := ev.last("done"); e == nil || e.Kind != "ftp" || e.File != "ios.bin" || e.Upload {
		t.Fatalf("event %+v", e)
	}

	// Upload into a subfolder.
	f.cmd(250, "CWD configs")
	if s := f.cmd(257, "PWD"); !strings.Contains(s, `"/configs"`) {
		t.Fatalf("PWD %s", s)
	}
	d = f.pasv()
	f.cmd(150, "STOR sw1-confg")
	d.Write([]byte("hostname sw1\n"))
	d.Close()
	f.expect(226)
	if b, _ := os.ReadFile(filepath.Join(dir, "configs", "sw1-confg")); string(b) != "hostname sw1\n" {
		t.Fatalf("stored %q", b)
	}
	// It stays inside the folder: above it is its top.
	f.cmd(250, "CWD ../../..")
	if s := f.cmd(257, "PWD"); !strings.Contains(s, `"/"`) {
		t.Fatalf("PWD %s", s)
	}
	f.cmd(550, "CWD /nothing")
	f.cmd(250, "CWD /configs")
	d = f.pasv()
	f.cmd(150, "LIST")
	list, _ := io.ReadAll(d)
	d.Close()
	f.expect(226)
	if !strings.Contains(string(list), "sw1-confg") {
		t.Fatalf("LIST %q", list)
	}
	// No overwrite unless allowed.
	f.cmd(553, "STOR sw1-confg")

	// Active mode only back to the device, never to a third address.
	f.cmd(504, "PORT 192,0,2,1,200,10")
	f.cmd(504, "EPRT |1|192.0.2.1|51210|")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	p := ln.Addr().(*net.TCPAddr).Port
	f.cmd(200, "PORT 127,0,0,1,%d,%d", p>>8, p&0xff)
	f.cmd(150, "NLST /")
	c, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	names, _ := io.ReadAll(c)
	c.Close()
	f.expect(226)
	if string(names) != "configs\r\nios.bin\r\n" {
		t.Fatalf("NLST %q", names)
	}
	f.cmd(221, "QUIT")
}

func TestFTPUploadsOffAndPassivePorts(t *testing.T) {
	m, _, dir := newManager(t)
	if _, err := m.Start(Config{Kind: "ftp", Folder: dir, Bind: "127.0.0.1", Port: freeTCP(t), PassivePorts: "80-90"}); err == nil {
		t.Fatal("passive ports below 1024 were accepted")
	}
	st, err := m.Start(Config{Kind: "ftp", Folder: dir, Bind: "127.0.0.1", Port: freeTCP(t), User: "dev", Password: "s3cret", PassivePorts: "52100-52110"})
	if err != nil {
		t.Fatal(err)
	}
	f := dialFTP(t, st.Port)
	f.cmd(331, "USER dev")
	f.cmd(230, "PASS s3cret")
	msg := f.cmd(227, "PASV")
	// (127,0,0,1,p1,p2)
	parts := strings.Split(msg[strings.Index(msg, "(")+1:strings.Index(msg, ")")], ",")
	hi, _ := strconv.Atoi(parts[4])
	lo, _ := strconv.Atoi(parts[5])
	if port := hi<<8 | lo; port < 52100 || port > 52110 {
		t.Fatalf("passive port %d outside the range", port)
	}
	f.cmd(550, "STOR x.bin")
}

// A device that reads the start of the file and closes (Cisco IOS checks
// size and header first) ended the copy itself: "checked", not an error.
func TestFTPDeviceStopsReading(t *testing.T) {
	m, ev, dir := newManager(t)
	if err := os.WriteFile(filepath.Join(dir, "big.bin"), data(32<<20), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := m.Start(Config{Kind: "ftp", Folder: dir, Bind: "127.0.0.1", Port: freeTCP(t)})
	if err != nil {
		t.Fatal(err)
	}
	f := dialFTP(t, st.Port)
	f.cmd(331, "USER %s", st.User)
	f.cmd(230, "PASS %s", st.Password)
	f.cmd(200, "TYPE I")
	d := f.pasv()
	f.cmd(150, "RETR big.bin")
	io.ReadFull(d, make([]byte, 4096))
	d.(*net.TCPConn).SetLinger(0)
	d.Close()
	f.expect(426)
	e := ev.last("checked")
	if e == nil || e.Kind != "ftp" || e.Error != "" {
		t.Fatalf("event %+v (error event %+v)", e, ev.last("error"))
	}
}

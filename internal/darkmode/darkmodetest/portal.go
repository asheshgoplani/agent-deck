// Package darkmodetest runs a fake freedesktop appearance portal on a private
// session bus, for tests of theme = "system" on Linux.
package darkmodetest

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/godbus/dbus/v5"
)

const (
	busName       = "org.freedesktop.portal.Desktop"
	objectPath    = "/org/freedesktop/portal/desktop"
	settingsIface = "org.freedesktop.portal.Settings"
	namespace     = "org.freedesktop.appearance"
	key           = "color-scheme"
)

// isolatedSessionConfig is a minimal dbus-daemon config that intentionally
// omits <standard_session_servicedirs/> and system includes so a developer
// desktop's real portal can never be auto-activated during a no-portal test.
const isolatedSessionConfig = `<!DOCTYPE busconfig PUBLIC "-//freedesktop//DTD D-Bus Bus Configuration 1.0//EN"
 "http://www.freedesktop.org/standards/dbus/1.0/busconfig.dtd">
<busconfig>
  <type>session</type>
  <listen>unix:tmpdir=/tmp</listen>
  <auth>EXTERNAL</auth>
  <policy context="default">
    <allow send_destination="*" eavesdrop="true"/>
    <allow eavesdrop="true"/>
    <allow own="*"/>
  </policy>
</busconfig>
`

// Portal is a fake org.freedesktop.portal.Desktop that serves one
// color-scheme value (0 no preference, 1 dark, 2 light).
type Portal struct {
	conn   *dbus.Conn
	inProc *inProcBus
	mu     sync.Mutex
	scheme uint32
}

// Read implements org.freedesktop.portal.Settings.Read. Like the real portal
// it wraps the value in a second variant.
func (p *Portal) Read(ns, k string) (dbus.Variant, *dbus.Error) {
	if ns != namespace || k != key {
		return dbus.Variant{}, dbus.NewError("org.freedesktop.portal.Error.NotFound", []interface{}{"setting not found"})
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return dbus.MakeVariant(dbus.MakeVariant(p.scheme)), nil
}

// Set changes the served value and emits SettingChanged, as the portal does
// when the desktop appearance changes.
func (p *Portal) Set(t testing.TB, scheme uint32) {
	t.Helper()
	p.mu.Lock()
	p.scheme = scheme
	p.mu.Unlock()
	if p.inProc != nil {
		p.inProc.emitSettingChanged(scheme)
		return
	}
	if err := p.conn.Emit(objectPath, settingsIface+".SettingChanged", namespace, key, dbus.MakeVariant(scheme)); err != nil {
		t.Fatalf("emit SettingChanged: %v", err)
	}
}

// Start launches a private session bus, points DBUS_SESSION_BUS_ADDRESS at it
// for the rest of the test, and serves scheme from a fake portal on it. With
// register false the bus runs without a portal.
//
// When dbus-daemon is installed it runs a real daemon with an isolated config
// file (no system service directories). In minimal containers without
// dbus-daemon it falls back to an in-process fake D-Bus socket server so tests
// still execute instead of skipping.
func Start(t testing.TB, scheme uint32, register bool) *Portal {
	t.Helper()
	daemon, err := exec.LookPath("dbus-daemon")
	if err != nil {
		return startInProc(t, scheme, register)
	}

	confPath := filepath.Join(t.TempDir(), "session.conf")
	if err := os.WriteFile(confPath, []byte(isolatedSessionConfig), 0o600); err != nil {
		t.Fatalf("write dbus-daemon config: %v", err)
	}
	cmd := exec.Command(daemon, "--config-file="+confPath, "--nofork", "--nopidfile", "--print-address=1")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("dbus-daemon stdout: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start dbus-daemon: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	addr, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatalf("read dbus-daemon address: %v", err)
	}
	addr = strings.TrimSpace(addr)
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", addr)

	conn, err := dbus.Connect(addr)
	if err != nil {
		t.Fatalf("connect to private bus: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	p := &Portal{conn: conn, scheme: scheme}
	if !register {
		return p
	}
	if err := conn.Export(p, objectPath, settingsIface); err != nil {
		t.Fatalf("export fake portal: %v", err)
	}
	reply, err := conn.RequestName(busName, dbus.NameFlagDoNotQueue)
	if err != nil || reply != dbus.RequestNameReplyPrimaryOwner {
		t.Fatalf("request %s: reply %v, err %v", busName, reply, err)
	}
	return p
}

type inProcBus struct {
	portal   *Portal
	register bool
	serial   atomic.Uint32

	mu    sync.Mutex
	conns map[net.Conn]*sync.Mutex
}

func startInProc(t testing.TB, scheme uint32, register bool) *Portal {
	t.Helper()
	sockPath := filepath.Join(t.TempDir(), "bus")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen fake dbus socket: %v", err)
	}
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+sockPath)

	p := &Portal{scheme: scheme}
	bus := &inProcBus{
		portal:   p,
		register: register,
		conns:    make(map[net.Conn]*sync.Mutex),
	}
	p.inProc = bus

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func(c net.Conn) {
				defer wg.Done()
				bus.serveConn(c)
			}(conn)
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		bus.mu.Lock()
		for c := range bus.conns {
			_ = c.Close()
		}
		bus.mu.Unlock()
		wg.Wait()
	})
	return p
}

func (b *inProcBus) serveConn(conn net.Conn) {
	wmu := &sync.Mutex{}
	b.mu.Lock()
	b.conns[conn] = wmu
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		delete(b.conns, conn)
		b.mu.Unlock()
		_ = conn.Close()
	}()

	br := bufio.NewReader(conn)
	if first, err := br.ReadByte(); err != nil || first != 0 {
		return
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		switch {
		case line == "AUTH":
			_, _ = io.WriteString(conn, "REJECTED EXTERNAL\r\n")
		case strings.HasPrefix(line, "AUTH EXTERNAL"):
			_, _ = io.WriteString(conn, "OK 0123456789abcdef0123456789abcdef\r\n")
		case line == "NEGOTIATE_UNIX_FD":
			_, _ = io.WriteString(conn, "ERROR\r\n")
		case line == "BEGIN":
			goto binaryLoop
		default:
			_, _ = io.WriteString(conn, "ERROR\r\n")
		}
	}

binaryLoop:
	for {
		msgType, serial, member, dest, body, order, err := readDBusMsg(br)
		if err != nil {
			return
		}
		if msgType != 1 { // METHOD_CALL
			continue
		}
		replySeq := b.serial.Add(1)
		switch member {
		case "Hello":
			var payload bytes.Buffer
			writeDBusString(&payload, ":1.1")
			b.writeLocked(conn, wmu, encodeDBusMsg(2, replySeq, serial, "", "", "", "org.freedesktop.DBus", "", "s", payload.Bytes()))
		case "Read":
			if !b.register || dest != busName {
				var payload bytes.Buffer
				writeDBusString(&payload, "The name "+dest+" was not provided by any .service files")
				b.writeLocked(conn, wmu, encodeDBusMsg(3, replySeq, serial, "", "", "", "org.freedesktop.DBus", "org.freedesktop.DBus.Error.ServiceUnknown", "s", payload.Bytes()))
				continue
			}
			ns, k, ok := readTwoStrings(body, order)
			if !ok || ns != namespace || k != key {
				var payload bytes.Buffer
				writeDBusString(&payload, "setting not found")
				b.writeLocked(conn, wmu, encodeDBusMsg(3, replySeq, serial, "", "", "", busName, "org.freedesktop.portal.Error.NotFound", "s", payload.Bytes()))
				continue
			}
			b.portal.mu.Lock()
			scheme := b.portal.scheme
			b.portal.mu.Unlock()
			var payload bytes.Buffer
			writeDBusSig(&payload, "v")
			writeDBusSig(&payload, "u")
			padBuf(&payload, 4)
			_ = binary.Write(&payload, binary.LittleEndian, scheme)
			b.writeLocked(conn, wmu, encodeDBusMsg(2, replySeq, serial, "", "", "", busName, "", "v", payload.Bytes()))
		default:
			b.writeLocked(conn, wmu, encodeDBusMsg(2, replySeq, serial, "", "", "", "org.freedesktop.DBus", "", "", nil))
		}
	}
}

func (b *inProcBus) emitSettingChanged(scheme uint32) {
	var payload bytes.Buffer
	writeDBusString(&payload, namespace)
	writeDBusString(&payload, key)
	writeDBusSig(&payload, "u")
	padBuf(&payload, 4)
	_ = binary.Write(&payload, binary.LittleEndian, scheme)
	msg := encodeDBusMsg(4, b.serial.Add(1), 0, objectPath, settingsIface, "SettingChanged", busName, "", "ssv", payload.Bytes())

	b.mu.Lock()
	snapshot := make(map[net.Conn]*sync.Mutex, len(b.conns))
	for c, m := range b.conns {
		snapshot[c] = m
	}
	b.mu.Unlock()
	for c, m := range snapshot {
		b.writeLocked(c, m, msg)
	}
}

func (b *inProcBus) writeLocked(conn net.Conn, wmu *sync.Mutex, msg []byte) {
	wmu.Lock()
	defer wmu.Unlock()
	_, _ = conn.Write(msg)
}

func readDBusMsg(r io.Reader) (msgType byte, serial uint32, member, dest string, body []byte, order binary.ByteOrder, err error) {
	var hdr [16]byte
	if _, err = io.ReadFull(r, hdr[:]); err != nil {
		return 0, 0, "", "", nil, nil, err
	}
	switch hdr[0] {
	case 'l':
		order = binary.LittleEndian
	case 'B':
		order = binary.BigEndian
	default:
		return 0, 0, "", "", nil, nil, errors.New("unknown endian")
	}
	msgType = hdr[1]
	bodyLen := order.Uint32(hdr[4:8])
	serial = order.Uint32(hdr[8:12])
	fieldsLen := order.Uint32(hdr[12:16])

	fieldsPad := (8 - (fieldsLen % 8)) % 8
	fieldsBuf := make([]byte, fieldsLen+fieldsPad)
	if _, err = io.ReadFull(r, fieldsBuf); err != nil {
		return 0, 0, "", "", nil, nil, err
	}
	body = make([]byte, bodyLen)
	if _, err = io.ReadFull(r, body); err != nil {
		return 0, 0, "", "", nil, nil, err
	}

	pos := 0
	limit := int(fieldsLen)
	for pos < limit {
		pos = (pos + 7) &^ 7
		if pos >= limit {
			break
		}
		code := fieldsBuf[pos]
		pos++
		if pos >= limit {
			break
		}
		sigLen := int(fieldsBuf[pos])
		pos++
		if pos+sigLen+1 > limit {
			break
		}
		sig := string(fieldsBuf[pos : pos+sigLen])
		pos += sigLen + 1
		switch sig {
		case "s", "o":
			pos = (pos + 3) &^ 3
			if pos+4 > limit {
				pos = limit
				break
			}
			n := int(order.Uint32(fieldsBuf[pos : pos+4]))
			pos += 4
			if pos+n+1 > limit {
				pos = limit
				break
			}
			val := string(fieldsBuf[pos : pos+n])
			pos += n + 1
			if code == 3 {
				member = val
			} else if code == 6 {
				dest = val
			}
		case "g":
			if pos >= limit {
				break
			}
			n := int(fieldsBuf[pos])
			pos += 1 + n + 1
		case "u":
			pos = (pos + 3) &^ 3
			pos += 4
		default:
			pos = limit
		}
	}
	return msgType, serial, member, dest, body, order, nil
}

func readTwoStrings(body []byte, order binary.ByteOrder) (string, string, bool) {
	pos := 0
	readStr := func() (string, bool) {
		pos = (pos + 3) &^ 3
		if pos+4 > len(body) {
			return "", false
		}
		n := int(order.Uint32(body[pos : pos+4]))
		pos += 4
		if pos+n+1 > len(body) {
			return "", false
		}
		s := string(body[pos : pos+n])
		pos += n + 1
		return s, true
	}
	a, ok := readStr()
	if !ok {
		return "", "", false
	}
	b, ok := readStr()
	return a, b, ok
}

func encodeDBusMsg(msgType byte, serial, replySerial uint32, objPath, iface, member, sender, errName, sig string, body []byte) []byte {
	var fields bytes.Buffer
	appendField := func(code byte, fsig string, writeVal func(*bytes.Buffer)) {
		padBuf(&fields, 8)
		fields.WriteByte(code)
		writeDBusSig(&fields, fsig)
		writeVal(&fields)
	}
	if objPath != "" {
		appendField(1, "o", func(b *bytes.Buffer) { writeDBusString(b, objPath) })
	}
	if iface != "" {
		appendField(2, "s", func(b *bytes.Buffer) { writeDBusString(b, iface) })
	}
	if member != "" {
		appendField(3, "s", func(b *bytes.Buffer) { writeDBusString(b, member) })
	}
	if errName != "" {
		appendField(4, "s", func(b *bytes.Buffer) { writeDBusString(b, errName) })
	}
	if replySerial != 0 {
		appendField(5, "u", func(b *bytes.Buffer) {
			padBuf(b, 4)
			_ = binary.Write(b, binary.LittleEndian, replySerial)
		})
	}
	if sender != "" {
		appendField(7, "s", func(b *bytes.Buffer) { writeDBusString(b, sender) })
	}
	if sig != "" {
		appendField(8, "g", func(b *bytes.Buffer) { writeDBusSig(b, sig) })
	}
	fieldsLen := dbusLength(fields.Len())
	padBuf(&fields, 8)

	var out bytes.Buffer
	out.WriteByte('l')
	out.WriteByte(msgType)
	out.WriteByte(0)
	out.WriteByte(1)
	_ = binary.Write(&out, binary.LittleEndian, dbusLength(len(body)))
	_ = binary.Write(&out, binary.LittleEndian, serial)
	_ = binary.Write(&out, binary.LittleEndian, fieldsLen)
	out.Write(fields.Bytes())
	out.Write(body)
	return out.Bytes()
}

func padBuf(b *bytes.Buffer, align int) {
	for b.Len()%align != 0 {
		b.WriteByte(0)
	}
}

func dbusLength(n int) uint32 {
	if n < 0 || int64(n) > math.MaxUint32 {
		panic("fake D-Bus length out of range")
	}
	return uint32(n)
}

func writeDBusString(b *bytes.Buffer, s string) {
	padBuf(b, 4)
	_ = binary.Write(b, binary.LittleEndian, dbusLength(len(s)))
	b.WriteString(s)
	b.WriteByte(0)
}

func writeDBusSig(b *bytes.Buffer, s string) {
	n := len(s)
	if n > math.MaxUint8 {
		panic("fake D-Bus signature too long")
	}
	b.WriteByte(byte(n))
	b.WriteString(s)
	b.WriteByte(0)
}

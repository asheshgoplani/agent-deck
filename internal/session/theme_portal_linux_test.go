//go:build linux

package session

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// With theme = "system" and no COLORFGBG, a Linux desktop that prefers light
// (portal color-scheme 2) must resolve to light.
//
// This test is intentionally self-contained (stdlib only, no dbus-daemon
// required) so it builds and runs on the base commit too: on the base commit
// dark-mode-go queries the bus name "org.freedesktop.appearance" instead of
// "org.freedesktop.portal.Desktop", receives ServiceUnknown, and falls back
// to "dark", failing the assertion below.
func TestResolveTheme_SystemReadsLinuxPortal(t *testing.T) {
	tempDir := t.TempDir()
	t.Setenv("HOME", tempDir)
	isolateConfigHomeXDG(t)
	t.Setenv("COLORFGBG", "")
	if err := os.MkdirAll(filepath.Join(tempDir, ".agent-deck"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := SaveUserConfig(&UserConfig{Theme: "system"}); err != nil {
		t.Fatal(err)
	}
	ClearUserConfigCache()
	t.Cleanup(ClearUserConfigCache)

	startFakeLinuxPortalBus(t, 2)
	if got := ResolveTheme(); got != "light" {
		t.Errorf("ResolveTheme() with the portal preferring light = %q, want %q", got, "light")
	}
}

// startFakeLinuxPortalBus listens on a private Unix domain socket speaking the
// subset of the D-Bus wire protocol needed for org.freedesktop.portal.Settings.Read.
// Only requests addressed to "org.freedesktop.portal.Desktop" succeed; any other
// destination (such as "org.freedesktop.appearance") receives ServiceUnknown.
func startFakeLinuxPortalBus(t *testing.T, scheme uint32) {
	t.Helper()
	sockPath := filepath.Join(t.TempDir(), "bus")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen fake dbus socket: %v", err)
	}
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+sockPath)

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
				defer c.Close()
				serveFakePortalConn(c, scheme)
			}(conn)
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		wg.Wait()
	})
}

func serveFakePortalConn(conn net.Conn, scheme uint32) {
	br := bufio.NewReader(conn)
	// Client starts D-Bus SASL with a single NUL byte.
	if b, err := br.ReadByte(); err != nil || b != 0 {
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
	var replySerial uint32
	for {
		msgType, serial, member, dest, body, order, err := readFakeDBusMessage(br)
		if err != nil {
			return
		}
		if msgType != 1 { // METHOD_CALL
			continue
		}
		replySerial++
		switch member {
		case "Hello":
			var payload bytes.Buffer
			writeDBusString(&payload, ":1.1")
			_ = writeFakeDBusMessage(conn, 2, replySerial, serial, "org.freedesktop.DBus", "", "s", payload.Bytes())
		case "Read":
			if dest != "org.freedesktop.portal.Desktop" {
				var payload bytes.Buffer
				writeDBusString(&payload, "The name "+dest+" was not provided by any .service files")
				_ = writeFakeDBusMessage(conn, 3, replySerial, serial, "org.freedesktop.DBus", "org.freedesktop.DBus.Error.ServiceUnknown", "s", payload.Bytes())
				continue
			}
			ns, key, ok := readTwoDBusStrings(body, order)
			if !ok || ns != "org.freedesktop.appearance" || key != "color-scheme" {
				var payload bytes.Buffer
				writeDBusString(&payload, "setting not found")
				_ = writeFakeDBusMessage(conn, 3, replySerial, serial, "org.freedesktop.portal.Desktop", "org.freedesktop.portal.Error.NotFound", "s", payload.Bytes())
				continue
			}
			// Settings.Read returns a variant containing a variant containing uint32.
			var payload bytes.Buffer
			writeDBusSig(&payload, "v")
			writeDBusSig(&payload, "u")
			padBuf(&payload, 4)
			_ = binary.Write(&payload, binary.LittleEndian, scheme)
			_ = writeFakeDBusMessage(conn, 2, replySerial, serial, "org.freedesktop.portal.Desktop", "", "v", payload.Bytes())
		default:
			_ = writeFakeDBusMessage(conn, 2, replySerial, serial, "org.freedesktop.DBus", "", "", nil)
		}
	}
}

func readFakeDBusMessage(r io.Reader) (msgType byte, serial uint32, member, dest string, body []byte, order binary.ByteOrder, err error) {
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

func readTwoDBusStrings(body []byte, order binary.ByteOrder) (string, string, bool) {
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

func writeFakeDBusMessage(w io.Writer, msgType byte, serial, replySerial uint32, sender, errName, sig string, body []byte) error {
	var fields bytes.Buffer
	appendField := func(code byte, fsig string, writeVal func(*bytes.Buffer)) {
		padBuf(&fields, 8)
		fields.WriteByte(code)
		writeDBusSig(&fields, fsig)
		writeVal(&fields)
	}
	if errName != "" {
		appendField(4, "s", func(b *bytes.Buffer) { writeDBusString(b, errName) })
	}
	appendField(5, "u", func(b *bytes.Buffer) {
		padBuf(b, 4)
		_ = binary.Write(b, binary.LittleEndian, replySerial)
	})
	if sender != "" {
		appendField(7, "s", func(b *bytes.Buffer) { writeDBusString(b, sender) })
	}
	if sig != "" {
		appendField(8, "g", func(b *bytes.Buffer) { writeDBusSig(b, sig) })
	}
	fieldsLen := uint32(fields.Len())
	padBuf(&fields, 8)

	var out bytes.Buffer
	out.WriteByte('l')
	out.WriteByte(msgType)
	out.WriteByte(0)
	out.WriteByte(1)
	_ = binary.Write(&out, binary.LittleEndian, uint32(len(body)))
	_ = binary.Write(&out, binary.LittleEndian, serial)
	_ = binary.Write(&out, binary.LittleEndian, fieldsLen)
	out.Write(fields.Bytes())
	out.Write(body)
	_, err := w.Write(out.Bytes())
	return err
}

func padBuf(b *bytes.Buffer, align int) {
	for b.Len()%align != 0 {
		b.WriteByte(0)
	}
}

func writeDBusString(b *bytes.Buffer, s string) {
	padBuf(b, 4)
	_ = binary.Write(b, binary.LittleEndian, uint32(len(s)))
	b.WriteString(s)
	b.WriteByte(0)
}

func writeDBusSig(b *bytes.Buffer, s string) {
	b.WriteByte(byte(len(s)))
	b.WriteString(s)
	b.WriteByte(0)
}

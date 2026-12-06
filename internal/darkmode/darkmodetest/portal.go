// Package darkmodetest runs a fake freedesktop appearance portal on a private
// session bus, for tests of theme = "system" on Linux.
package darkmodetest

import (
	"bufio"
	"os/exec"
	"strings"
	"sync"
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

// Portal is a fake org.freedesktop.portal.Desktop that serves one
// color-scheme value (0 no preference, 1 dark, 2 light).
type Portal struct {
	conn   *dbus.Conn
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
	if err := p.conn.Emit(objectPath, settingsIface+".SettingChanged", namespace, key, dbus.MakeVariant(scheme)); err != nil {
		t.Fatalf("emit SettingChanged: %v", err)
	}
}

// Start launches a private dbus-daemon, points DBUS_SESSION_BUS_ADDRESS at
// it for the rest of the test, and serves scheme from a fake portal on it.
// With register false the bus runs without a portal. The test is skipped
// when dbus-daemon is not installed.
func Start(t testing.TB, scheme uint32, register bool) *Portal {
	t.Helper()
	daemon, err := exec.LookPath("dbus-daemon")
	if err != nil {
		t.Skip("dbus-daemon not installed")
	}
	cmd := exec.Command(daemon, "--session", "--nofork", "--nopidfile", "--print-address=1")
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

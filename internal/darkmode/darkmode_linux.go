//go:build linux

package darkmode

import (
	"context"
	"errors"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	portalBusName       = "org.freedesktop.portal.Desktop"
	portalObjectPath    = "/org/freedesktop/portal/desktop"
	portalReadMethod    = "org.freedesktop.portal.Settings.Read"
	appearanceNamespace = "org.freedesktop.appearance"
	colorSchemeKey      = "color-scheme"
)

// detectTimeout bounds the query: theme resolution runs at startup, and a
// wedged portal must not stall it.
const detectTimeout = 2 * time.Second

var errNoColorScheme = errors.New("darkmode: portal returned no color-scheme value")

func isDarkMode() (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), detectTimeout)
	defer cancel()

	// A private connection: the shared dbus.SessionBus() belongs to the whole
	// process and must not be closed here. No autolaunch: with no session bus
	// to find, godbus would run dbus-launch and leave a new bus daemon behind.
	conn, err := dbus.SessionBusPrivateNoAutoStartup(dbus.WithContext(ctx))
	if err != nil {
		return false, err
	}
	defer conn.Close()
	if err := conn.Auth(nil); err != nil {
		return false, err
	}
	if err := conn.Hello(); err != nil {
		return false, err
	}

	var reply dbus.Variant
	err = conn.Object(portalBusName, portalObjectPath).
		CallWithContext(ctx, portalReadMethod, 0, appearanceNamespace, colorSchemeKey).
		Store(&reply)
	if err != nil {
		return false, err
	}
	scheme, ok := variantUint32(reply)
	if !ok {
		return false, errNoColorScheme
	}
	return colorSchemeIsDark(scheme), nil
}

// variantUint32 unwraps the Settings.Read reply. Read returns the value
// wrapped in a second variant (wire signature v holding v holding u), so it
// unwraps until it reaches the number, with a bound.
func variantUint32(v dbus.Variant) (uint32, bool) {
	value := v.Value()
	for range 4 {
		switch typed := value.(type) {
		case dbus.Variant:
			value = typed.Value()
		case uint32:
			return typed, true
		default:
			return 0, false
		}
	}
	return 0, false
}

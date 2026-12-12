//go:build linux

package darkmode

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/godbus/dbus/v5"
	dark "github.com/thiagokokada/dark-mode-go"
)

const (
	portalBusName       = "org.freedesktop.portal.Desktop"
	portalObjectPath    = "/org/freedesktop/portal/desktop"
	portalSettingsIface = "org.freedesktop.portal.Settings"
	portalReadMethod    = portalSettingsIface + ".Read"
	portalChangedMember = "SettingChanged"
	appearanceNamespace = "org.freedesktop.appearance"
	colorSchemeKey      = "color-scheme"
)

// detectTimeout bounds the query and initial bus connect: theme resolution runs
// at startup, and a wedged portal or unreachable bus address must not stall it.
const detectTimeout = 2 * time.Second

var (
	errNoColorScheme = errors.New("darkmode: portal returned no color-scheme value")
	errNoSessionBus  = errors.New("darkmode: no session bus address found")
)

// dialDBus is a test seam around dbus.Dial.
var dialDBus = dbus.Dial

func sessionBusAddress() (string, error) {
	if addr := os.Getenv("DBUS_SESSION_BUS_ADDRESS"); addr != "" && addr != "autolaunch:" {
		return addr, nil
	}
	runtimeDir := os.Getenv("XDG_RUNTIME_DIR")
	if runtimeDir == "" {
		runtimeDir = fmt.Sprintf("/run/user/%d", os.Getuid())
	}
	busSocket := filepath.Join(runtimeDir, "bus")
	if _, err := os.Stat(busSocket); err == nil {
		return "unix:path=" + dbus.EscapeBusAddressValue(busSocket), nil
	}
	sessionFile := filepath.Join(runtimeDir, "dbus-session")
	if f, err := os.Open(sessionFile); err == nil {
		defer f.Close()
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			if addr, ok := strings.CutPrefix(strings.TrimSpace(sc.Text()), "DBUS_SESSION_BUS_ADDRESS="); ok && addr != "" && addr != "autolaunch:" {
				return addr, nil
			}
		}
	}
	return "", errNoSessionBus
}

// dialSessionBus opens a private, no-autolaunch D-Bus session connection.
// connectCtx bounds dialing, Auth, and Hello (including tcp: bus addresses
// where godbus's Dial does not inspect WithContext). connCtx governs the
// connection's lifetime after setup succeeds.
func dialSessionBus(connectCtx, connCtx context.Context) (*dbus.Conn, error) {
	addr, err := sessionBusAddress()
	if err != nil {
		return nil, err
	}

	type dialResult struct {
		conn *dbus.Conn
		err  error
	}
	ch := make(chan dialResult, 1)
	go func() {
		conn, derr := dialDBus(addr, dbus.WithContext(connCtx))
		ch <- dialResult{conn: conn, err: derr}
	}()

	var conn *dbus.Conn
	select {
	case res := <-ch:
		if res.err != nil {
			return nil, res.err
		}
		conn = res.conn
	case <-connectCtx.Done():
		go func() {
			if res := <-ch; res.conn != nil {
				_ = res.conn.Close()
			}
		}()
		return nil, connectCtx.Err()
	}

	var setupDone atomic.Bool
	stopWatch := make(chan struct{})
	go func() {
		select {
		case <-connectCtx.Done():
			if !setupDone.Load() {
				_ = conn.Close()
			}
		case <-stopWatch:
		}
	}()
	defer close(stopWatch)

	if err := conn.Auth(nil); err != nil {
		_ = conn.Close()
		if connectCtx.Err() != nil {
			return nil, connectCtx.Err()
		}
		return nil, err
	}
	if err := conn.Hello(); err != nil {
		_ = conn.Close()
		if connectCtx.Err() != nil {
			return nil, connectCtx.Err()
		}
		return nil, err
	}
	setupDone.Store(true)
	return conn, nil
}

func isDarkMode() (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), detectTimeout)
	defer cancel()

	// Private connection, no autolaunch: never close the process-wide shared
	// dbus.SessionBus() and never spawn dbus-launch when no session bus exists.
	conn, err := dialSessionBus(ctx, ctx)
	if err != nil {
		return false, err
	}
	defer conn.Close()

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

func watchDarkMode(ctx context.Context) (<-chan bool, <-chan error, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	factory := dark.ChangeWatcherFactoryFunc(func() (dark.ChangeWatcher, error) {
		return startPortalChangeWatcher(ctx)
	})
	return dark.NewWatcher(dark.ModeCheckerFunc(IsDarkMode), factory).Watch(ctx)
}

type portalChangeWatcher struct {
	updates <-chan struct{}
	errs    <-chan error
	stop    func() error
}

func (w *portalChangeWatcher) Updates() <-chan struct{} { return w.updates }
func (w *portalChangeWatcher) Errors() <-chan error     { return w.errs }
func (w *portalChangeWatcher) Stop() error              { return w.stop() }

func startPortalChangeWatcher(watchCtx context.Context) (dark.ChangeWatcher, error) {
	connectCtx, cancel := context.WithTimeout(watchCtx, detectTimeout)
	defer cancel()

	conn, err := dialSessionBus(connectCtx, watchCtx)
	if err != nil {
		return nil, err
	}

	matchOptions := []dbus.MatchOption{
		dbus.WithMatchInterface(portalSettingsIface),
		dbus.WithMatchMember(portalChangedMember),
		dbus.WithMatchObjectPath(portalObjectPath),
	}
	if err := conn.AddMatchSignalContext(connectCtx, matchOptions...); err != nil {
		_ = conn.Close()
		return nil, err
	}

	signalCh := make(chan *dbus.Signal, 8)
	conn.Signal(signalCh)

	updates := make(chan struct{}, 1)
	errs := make(chan error, 1)
	done := make(chan struct{})

	go func() {
		defer close(updates)
		defer close(errs)

		for {
			select {
			case <-done:
				return
			case sig, ok := <-signalCh:
				if !ok {
					return
				}
				if sig == nil || len(sig.Body) < 2 {
					continue
				}
				ns, ok := sig.Body[0].(string)
				if !ok || ns != appearanceNamespace {
					continue
				}
				key, ok := sig.Body[1].(string)
				if !ok || key != colorSchemeKey {
					continue
				}
				select {
				case updates <- struct{}{}:
				default:
				}
			}
		}
	}()

	var stopOnce sync.Once
	stop := func() error {
		var closeErr error
		stopOnce.Do(func() {
			close(done)
			_ = conn.RemoveMatchSignal(matchOptions...)
			conn.RemoveSignal(signalCh)
			closeErr = conn.Close()
		})
		return closeErr
	}

	return &portalChangeWatcher{
		updates: updates,
		errs:    errs,
		stop:    stop,
	}, nil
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

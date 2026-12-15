//go:build (linux || freebsd || openbsd || netbsd) && !android

package tray

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"fyne.io/systray"
	"github.com/godbus/dbus/v5"

	"github.com/intercarve/tailmix-tray/internal/icon"
	"github.com/intercarve/tailmix-tray/internal/model"
)

// setIdentity names the StatusNotifierItem. The library uses the title it
// has when the item is exported as the item's Id, which tray hosts use to
// remember settings such as "always shown", so it must be set first and
// never change. Hosts show it as the item's name.
func setIdentity() { systray.SetTitle("tailmix") }

func setIcon(state model.Icon, style icon.Style) { systray.SetIcon(icon.PNG(state, style)) }

// runPlatform runs the tray until stop is closed. The library calls its
// ready callback before it exports the item on D-Bus, so anything the
// callback sets can be lost and the item can show stale state until its next
// change. Hold ready back until start has exported the item.
//
// Without a session bus the library only logs, leaves no item and later
// panics closing a connection it never made, so check for one first.
func runPlatform(ready func(), stop <-chan struct{}) error {
	if _, err := dbus.SessionBus(); err != nil {
		return fmt.Errorf("no D-Bus session bus, so no tray to show: %w", err)
	}
	exported := make(chan struct{})
	start, end := systray.RunWithExternalLoop(func() {
		<-exported
		ready()
	}, nil)
	start()
	close(exported)
	if conn, err := dbus.SessionBus(); err == nil {
		go keepRegistered(conn, stop)
	}
	<-stop
	end()
	return nil
}

const (
	watcherName = "org.kde.StatusNotifierWatcher"
	watcherPath = "/StatusNotifierWatcher"
	itemPath    = "/StatusNotifierItem" // the library's
)

// Registering with a tray host: how long to give a new host to export its
// watcher, doubling between tries up to the longest. Tries go on for as
// long as the host is there and refuses.
var (
	registerWait    = time.Second
	registerMaxWait = 30 * time.Second
)

// retryWait is the wait before try n+1, after n tries.
func retryWait(n int) time.Duration {
	wait := registerWait
	for range n {
		if wait >= registerMaxWait {
			break
		}
		wait *= 2
	}
	return min(wait, registerMaxWait)
}

// keepRegistered registers the item with each new tray host, and with the
// one already there when it starts, until stop is closed.
//
// The library means to do this, but its loop ends for good at the first
// signal on the shared connection with fewer than three arguments, and then
// the icon is lost at the next panel restart or suspend
// (https://github.com/fyne-io/systray/issues/131). This registers whether
// or not the library also did. The watchers of KDE, GNOME's AppIndicator
// extension, waybar, XFCE, LXQt, xapp (Cinnamon, MATE), snixembed and
// Budgie all take a repeated registration without showing a second icon.
// Remove it once a release has the fix
// (https://github.com/fyne-io/systray/pull/132).
//
// A dead library loop also leaves its signal channel full, so godbus parks
// a goroutine for each later signal on the connection until the tray exits.
// Only the library's fix ends that; the tray's connection carries few
// signals, mostly panel restarts, so it is small.
func keepRegistered(conn *dbus.Conn, stop <-chan struct{}) {
	signals, err := watchHosts(conn)
	if err != nil {
		log.Printf("watch for tray hosts: %v", err)
		return
	}
	registerWithHosts(conn, signals, stop)
}

// watchHosts subscribes to tray hosts appearing and leaving. The channel
// gets every signal on conn.
func watchHosts(conn *dbus.Conn) (chan *dbus.Signal, error) {
	if err := conn.AddMatchSignal(
		dbus.WithMatchObjectPath("/org/freedesktop/DBus"),
		dbus.WithMatchInterface("org.freedesktop.DBus"),
		dbus.WithMatchSender("org.freedesktop.DBus"),
		dbus.WithMatchMember("NameOwnerChanged"),
		dbus.WithMatchArg(0, watcherName),
	); err != nil {
		return nil, err
	}
	signals := make(chan *dbus.Signal, 16)
	conn.Signal(signals)
	return signals, nil
}

func isClosed(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

// tryTimeout bounds one registration with a tray host, and the check for a
// host after a failed one.
var tryTimeout = 5 * time.Second

// hostPresent reports whether a tray host is running. Tests replace it.
var hostPresent = func(ctx context.Context, conn *dbus.Conn) (bool, error) {
	var owned bool
	err := conn.BusObject().CallWithContext(ctx, "org.freedesktop.DBus.NameHasOwner", dbus.FlagNoAutoStart, watcherName).Store(&owned)
	return owned, err
}

// registerItem registers the item with the tray host. It never asks the
// bus to start a host: with none running, the call fails with
// ServiceUnknown. Tests replace it.
var registerItem = func(ctx context.Context, conn *dbus.Conn) error {
	return conn.Object(watcherName, watcherPath).CallWithContext(ctx, watcherName+".RegisterStatusNotifierItem", dbus.FlagNoAutoStart, itemPath).Err
}

// tryResult is how a try to register went.
type tryResult int

const (
	registered tryResult = iota
	noHost               // nothing to register with; a new host is announced
	retry                // a host is there, or may be, and refused
)

// tryRegister registers the item once, giving up after timeout. After a
// failure it asks the bus whether a host is there at all, since a missing
// host can show up as different errors, with time of its own: a try that
// ran out of time asks too. Canceling stop ends both.
func tryRegister(stop context.Context, conn *dbus.Conn, timeout time.Duration) (tryResult, error) {
	ctx, cancel := context.WithTimeout(stop, timeout)
	err := registerItem(ctx, conn)
	cancel()
	if err == nil {
		return registered, nil
	}
	var dbusErr dbus.Error
	if errors.As(err, &dbusErr) && dbusErr.Name == "org.freedesktop.DBus.Error.ServiceUnknown" {
		return noHost, err
	}
	if stop.Err() != nil {
		return retry, err
	}
	ctx, cancel = context.WithTimeout(stop, timeout)
	defer cancel()
	if owned, perr := hostPresent(ctx, conn); perr == nil && !owned {
		return noHost, err
	}
	return retry, err
}

// registerWithHosts registers the item with each tray host that appears,
// retrying while a host is there and refuses. Each try runs in the
// background, so a slow host never holds up seeing a new one or quitting.
func registerWithHosts(conn *dbus.Conn, signals chan *dbus.Signal, stop <-chan struct{}) {
	defer conn.RemoveSignal(signals)
	type outcome struct {
		res tryResult
		err error
	}
	var (
		next    <-chan time.Time // the next try, if one is due
		running <-chan outcome   // the try in progress, if any
		cancel  = func() {}      // stops it
		tries   = 0
	)
	defer func() { cancel() }()
	// A host may already be there, or appear while the library starts,
	// before either watches: try once. With no host, the try says so.
	next = time.After(registerWait)
	for {
		select {
		case <-stop:
			return
		case sig, ok := <-signals:
			if !ok {
				return // The connection closed.
			}
			if sig.Name != "org.freedesktop.DBus.NameOwnerChanged" || sig.Sender != "org.freedesktop.DBus" || len(sig.Body) != 3 {
				continue
			}
			if name, _ := sig.Body[0].(string); name != watcherName {
				continue
			}
			// A host came or went: whatever was under way was for the old
			// one.
			cancel()
			cancel, running, tries, next = func() {}, nil, 0, nil
			if owner, _ := sig.Body[2].(string); owner != "" {
				next = time.After(registerWait)
			}
		case <-next:
			next = nil
			if isClosed(stop) {
				return // Quitting: the connection is closing.
			}
			ctx, c := context.WithCancel(context.Background())
			done := make(chan outcome, 1)
			timeout := tryTimeout
			go func() {
				res, err := tryRegister(ctx, conn, timeout)
				done <- outcome{res, err}
			}()
			cancel, running = c, done
		case o := <-running:
			cancel()
			cancel, running = func() {}, nil
			tries++
			if o.res == retry {
				if tries == 5 {
					log.Printf("register with the tray host, still trying: %v", o.err)
				}
				next = time.After(retryWait(tries))
			}
		}
	}
}

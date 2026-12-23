// Package notify implements clip.Notifier on top of the freedesktop.org Desktop
// Notifications service (org.freedesktop.Notifications on the D-Bus session
// bus), in pure Go with no helper binary such as notify-send.
//
// # Replace, don't stack
//
// A burst of screenshots would otherwise bury the desktop in popups. Instead,
// every notification asks the server to replace the previous one, so the user
// sees a single popup that updates in place. The spec lets a client do that by
// passing the ID of its last notification as "replaces_id".
//
// That ID is only meaningful while it still refers to our notification, so the
// Notifier forgets it in two situations (see watch):
//
//   - The notification was closed (expired or dismissed). Servers differ in what
//     they do with the ID of a notification that no longer exists, so we do not
//     rely on it and simply start a fresh one.
//   - The notification server itself was replaced, e.g. by restarting Cinnamon.
//     A new server numbers its notifications from scratch, so a stale ID could
//     overwrite an unrelated notification from another application.
package notify

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/naheeju/klip-desktop/clip"
)

// Compile-time proof that Notifier satisfies the port it exists to implement.
var _ clip.Notifier = (*Notifier)(nil)

// ErrClosed is returned by Notify after Close.
var ErrClosed = errors.New("notify: notifier is closed")

const (
	appName = "klip"

	// iconName is a theme icon name, not a file path: the desktop looks it up in
	// the icon theme. It only shows up once the package installs an icon called
	// "klip" (for example into hicolor/scalable/apps); until then the popup is
	// simply shown without an icon.
	iconName = "klip"

	service = "org.freedesktop.Notifications"
	path    = dbus.ObjectPath("/org/freedesktop/Notifications")

	// expireDefault is the spec's way of saying "use your own timeout". We leave
	// the duration to the desktop on purpose, so the user's settings win.
	expireDefault int32 = -1

	// callTimeout bounds one Notify call. Receive waits for the notification
	// before it returns, and with it the phone's ack, so a hung notification
	// daemon must not be allowed to stall clip delivery.
	callTimeout = 2 * time.Second
)

// signalBuffer is how many D-Bus signals may queue up for watch. Every
// application on the bus emits NotificationClosed, so a busy desktop produces
// a steady trickle; this only has to absorb short bursts.
const signalBuffer = 16

// Notifier shows desktop notifications. It is safe for concurrent use.
//
// Create it with New and release it with Close. New fails on a machine without
// a session bus (SSH session, container); main should treat that as "run
// without notifications" and pass a literal nil to clip.NewService. Passing a
// nil *Notifier would produce a non-nil interface that panics when called.
type Notifier struct {
	conn *dbus.Conn
	obj  dbus.BusObject

	// timeout is callTimeout, held in a field so tests can shorten it.
	timeout time.Duration

	// callMu serialises Notify calls. Without it two concurrent calls would both
	// read the same lastID and the second would not replace the first.
	callMu sync.Mutex

	// stateMu guards lastID. It is separate from callMu on purpose: watch needs
	// it to forget an ID and must never wait behind a slow D-Bus call.
	stateMu sync.Mutex
	lastID  uint32 // 0 means "nothing to replace"

	closed atomic.Bool
	done   chan struct{} // closed when watch exits
}

// New connects to the session bus. It does not check that a notification
// server is running: that is only known at call time, and servers come and go.
func New() (*Notifier, error) {
	// A private connection rather than dbus.SessionBus(): the shared one must
	// not be closed, and we want Close to release everything we opened.
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return nil, fmt.Errorf("notify: connect to session bus (is DBUS_SESSION_BUS_ADDRESS set?): %w", err)
	}

	n := &Notifier{
		conn:    conn,
		obj:     conn.Object(service, path),
		timeout: callTimeout,
		done:    make(chan struct{}),
	}

	// Register the channel before adding the match rules, so no signal that the
	// bus starts routing to us can be missed.
	signals := make(chan *dbus.Signal, signalBuffer)
	conn.Signal(signals)

	if err := n.subscribe(); err != nil {
		conn.Close()
		return nil, err
	}

	go n.watch(signals)
	return n, nil
}

// subscribe asks the bus to route the two signals we care about to us.
func (n *Notifier) subscribe() error {
	err := n.conn.AddMatchSignal(
		dbus.WithMatchObjectPath(path),
		dbus.WithMatchInterface(service),
		dbus.WithMatchMember("NotificationClosed"),
	)
	if err != nil {
		return fmt.Errorf("notify: subscribe to NotificationClosed: %w", err)
	}

	// The bus announces ownership changes of well-known names. Filtering on
	// arg0 keeps us from waking up for every unrelated name on the bus.
	err = n.conn.AddMatchSignal(
		dbus.WithMatchSender("org.freedesktop.DBus"),
		dbus.WithMatchInterface("org.freedesktop.DBus"),
		dbus.WithMatchMember("NameOwnerChanged"),
		dbus.WithMatchArg(0, service),
	)
	if err != nil {
		return fmt.Errorf("notify: subscribe to NameOwnerChanged: %w", err)
	}
	return nil
}

// Notify shows a notification, replacing the previous one if it is still on
// screen.
//
// title and body are passed through verbatim. The spec allows servers to
// interpret a small markup language in the body, so never pass untrusted text
// here. clip.Service only sends sizes, never clip content.
func (n *Notifier) Notify(ctx context.Context, title, body string) error {
	if n.closed.Load() {
		return ErrClosed
	}

	n.callMu.Lock()
	defer n.callMu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, n.timeout)
	defer cancel()

	call := n.obj.CallWithContext(ctx, service+".Notify", 0,
		appName,
		n.replaceID(),
		iconName,
		title,
		body,
		[]string{},                // actions: none, the popup is informational
		map[string]dbus.Variant{}, // hints: none
		expireDefault,
	)

	var id uint32
	if err := call.Store(&id); err != nil {
		return fmt.Errorf("notify: show notification: %w", err)
	}

	n.stateMu.Lock()
	n.lastID = id
	n.stateMu.Unlock()
	return nil
}

// Close stops listening and releases the bus connection. It is safe to call
// more than once.
func (n *Notifier) Close() error {
	if n.closed.Swap(true) {
		return nil
	}
	// Closing the connection also closes the signal channel, which ends watch.
	err := n.conn.Close()
	<-n.done
	return err
}

// watch forgets the remembered notification ID when it stops being valid.
// It runs until the connection closes.
func (n *Notifier) watch(signals <-chan *dbus.Signal) {
	defer close(n.done)

	for sig := range signals {
		// Bodies come from other processes on the bus, so check shape and type
		// instead of indexing blindly.
		if len(sig.Body) == 0 {
			continue
		}

		switch sig.Name {
		case service + ".NotificationClosed":
			if id, ok := sig.Body[0].(uint32); ok {
				n.onClosed(id)
			}
		case "org.freedesktop.DBus.NameOwnerChanged":
			// The match rule already filtered for our service name.
			n.onServerChanged()
		}
	}
}

// onClosed forgets id if it is the notification we would replace next. Closures
// of other applications' notifications are none of our business.
func (n *Notifier) onClosed(id uint32) {
	n.stateMu.Lock()
	defer n.stateMu.Unlock()
	if n.lastID == id {
		n.lastID = 0
	}
}

// onServerChanged forgets the ID unconditionally: IDs belong to one server, and
// the previous one is gone.
func (n *Notifier) onServerChanged() {
	n.stateMu.Lock()
	n.lastID = 0
	n.stateMu.Unlock()
}

func (n *Notifier) replaceID() uint32 {
	n.stateMu.Lock()
	defer n.stateMu.Unlock()
	return n.lastID
}

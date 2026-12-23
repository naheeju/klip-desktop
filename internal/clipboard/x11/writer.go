// Package x11 implements clip.ClipboardWriter on top of the X11 CLIPBOARD
// selection (the one Ctrl+V reads), in pure Go with no cgo and no helper binary.
//
// # How X11 clipboards work (read this before changing anything)
//
// X11 has no clipboard storage. There is only an *owner*: the client that last
// claimed the CLIPBOARD selection. When another program wants to paste, the X
// server asks the owner to convert the selection into a requested format
// ("target"), and the owner answers by writing the data into a property on the
// requester's window. So "copying" means "become the owner and keep serving
// requests", which is why this daemon has to stay alive for pastes to work.
//
// That has three consequences that shape this file:
//
//  1. We run an event loop that answers SelectionRequest events.
//  2. Large payloads cannot be sent in one request. They go through the INCR
//     protocol, a chunked transfer paced by the requester deleting a property.
//  3. When someone else copies, we receive SelectionClear and must drop our
//     data, otherwise a 25 MiB screenshot would stay in RAM forever.
package x11

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xfixes"
	"github.com/jezek/xgb/xproto"
	"github.com/naheeju/klip-desktop/clip"
	"github.com/naheeju/klip-desktop/domain"
)

// Compile-time proof that Writer satisfies the port it exists to implement.
var _ clip.ClipboardWriter = (*Writer)(nil)

// ErrClosed is returned by Write after Close.
var ErrClosed = errors.New("x11: writer is closed")

const (
	// serverTimeout bounds how long we wait for a round trip to the X server.
	serverTimeout = 2 * time.Second

	// transferIdleTimeout is how long an INCR transfer may sit idle before we
	// give up on it. A requester that crashes mid-paste never deletes the
	// property, so without this the transfer would leak forever.
	transferIdleTimeout = 30 * time.Second

	// sweepInterval is how often idle INCR transfers are reaped.
	sweepInterval = 10 * time.Second
)

// atoms holds the interned atoms we use. An atom is the X server's integer
// handle for a string; interning once at startup avoids a round trip per paste.
type atoms struct {
	clipboard xproto.Atom
	targets   xproto.Atom
	timestamp xproto.Atom
	incr      xproto.Atom
	utf8      xproto.Atom // UTF8_STRING
	textUTF8  xproto.Atom // text/plain;charset=utf-8
	textPlain xproto.Atom // text/plain
	tsProp    xproto.Atom // scratch property used to learn the server time
	selProp   xproto.Atom // where other owners put the content we ask for
	png       xproto.Atom // image/png
}

// target describes how to answer a request for one format.
type target struct {
	typ  xproto.Atom // property type to reply with
	data []byte
	lazy *conversion // set instead of data while a format is being produced
}

// offer is everything we currently advertise on the clipboard.
type offer struct {
	at      xproto.Timestamp       // server time at which we took ownership
	order   []xproto.Atom          // formats, in the order we advertise them
	targets map[xproto.Atom]target // format -> how to answer it
}

// transfer is the state of one in-flight INCR transfer.
type transfer struct {
	data       []byte
	typ        xproto.Atom
	off        int
	lastActive time.Time
}

// transferKey identifies an INCR transfer: one requester window and the
// property we are streaming chunks into.
type transferKey struct {
	win  xproto.Window
	prop xproto.Atom
}

// Writer owns the X11 CLIPBOARD selection on behalf of the daemon.
//
// It is safe for concurrent use. Create it with New and release it with Close.
type Writer struct {
	conn     *xgb.Conn
	win      xproto.Window // hidden window we own the selection with
	atoms    atoms
	maxChunk int // largest payload we put in a single request
	log      *slog.Logger
	done     chan struct{} // closed when the event loop exits

	copies   chan domain.ClipItem // text copied by other programs
	watchErr error                // why watching is unavailable, if it is

	// State of a chunked read, owned by the event loop goroutine.
	receiving    bool
	incoming     []byte
	incomingType domain.ClipType

	// writeMu serialises Write calls, so two writes can never interleave their
	// "build offer, learn time, claim ownership" sequence. It also guards
	// mimeAtoms.
	writeMu   sync.Mutex
	mimeAtoms map[string]xproto.Atom

	// mu guards the state shared with the event loop goroutine.
	mu        sync.Mutex
	cur       *offer
	transfers map[transferKey]*transfer
	tsWait    chan xproto.Timestamp
	closed    bool
}

// New connects to the X server named by $DISPLAY and prepares to own the
// clipboard. It returns an error if there is no reachable X server, which is
// the normal outcome on a headless machine or a pure-Wayland session.
func New(log *slog.Logger) (*Writer, error) {
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}

	conn, err := xgb.NewConn()
	if err != nil {
		return nil, fmt.Errorf("x11: connect to X server (is DISPLAY set?): %w", err)
	}

	w := &Writer{
		conn:      conn,
		log:       log,
		done:      make(chan struct{}),
		copies:    make(chan domain.ClipItem, 1),
		mimeAtoms: make(map[string]xproto.Atom),
		transfers: make(map[transferKey]*transfer),
	}
	if err := w.init(); err != nil {
		conn.Close()
		return nil, err
	}

	// Writing still works without XFixes, so this is not fatal.
	w.watchErr = w.initWatch()

	go w.loop()
	go w.sweepLoop()
	return w, nil
}

// init creates the hidden window and interns the atoms we need.
func (w *Writer) init() error {
	setup := xproto.Setup(w.conn)
	screen := setup.DefaultScreen(w.conn)

	// A request may not exceed MaximumRequestLength 4-byte units. Leave headroom
	// for the request header so a full chunk always fits in one request. (We do
	// not enable BIG-REQUESTS: INCR makes that unnecessary.)
	w.maxChunk = int(setup.MaximumRequestLength)*4 - 1024
	if w.maxChunk < 4096 {
		w.maxChunk = 4096
	}

	wid, err := xproto.NewWindowId(w.conn)
	if err != nil {
		return fmt.Errorf("x11: allocate window id: %w", err)
	}
	w.win = wid

	// An InputOnly window is never drawn or mapped; it exists purely to be the
	// selection owner and to receive events. PropertyChange is needed to learn
	// the server time (see serverTime).
	err = xproto.CreateWindowChecked(w.conn, 0, wid, screen.Root,
		0, 0, 1, 1, 0, xproto.WindowClassInputOnly, 0,
		xproto.CwEventMask, []uint32{xproto.EventMaskPropertyChange}).Check()
	if err != nil {
		return fmt.Errorf("x11: create window: %w", err)
	}

	names := []string{
		"CLIPBOARD", "TARGETS", "TIMESTAMP", "INCR",
		"UTF8_STRING", "text/plain;charset=utf-8", "text/plain", "KLIP_TIMESTAMP",
		"KLIP_SELECTION", "image/png",
	}
	got, err := w.intern(names...)
	if err != nil {
		return err
	}
	w.atoms = atoms{
		clipboard: got[0], targets: got[1], timestamp: got[2], incr: got[3],
		utf8: got[4], textUTF8: got[5], textPlain: got[6], tsProp: got[7],
		selProp: got[8], png: got[9],
	}
	return nil
}

// intern resolves atom names. Requests are pipelined (all sent before any reply
// is read), so this costs one round trip no matter how many names there are.
func (w *Writer) intern(names ...string) ([]xproto.Atom, error) {
	cookies := make([]xproto.InternAtomCookie, len(names))
	for i, n := range names {
		cookies[i] = xproto.InternAtom(w.conn, false, uint16(len(n)), n)
	}
	out := make([]xproto.Atom, len(names))
	for i, c := range cookies {
		r, err := c.Reply()
		if err != nil {
			return nil, fmt.Errorf("x11: intern atom %q: %w", names[i], err)
		}
		out[i] = r.Atom
	}
	return out, nil
}

// Write makes item the current clipboard content.
//
// It returns once we own the selection, at which point Ctrl+V anywhere yields
// the item. The data is served lazily from memory until another program copies.
func (w *Writer) Write(ctx context.Context, item domain.ClipItem) error {
	w.writeMu.Lock()
	defer w.writeMu.Unlock()

	if err := ctx.Err(); err != nil {
		return err
	}

	// Check for closure before touching the connection: on a closed writer the
	// first X request would fail with a raw EOF, which tells the caller nothing.
	// (The check is repeated below when the offer is published, because Close
	// can still race with us in between.)
	w.mu.Lock()
	closed := w.closed
	w.mu.Unlock()
	if closed {
		return ErrClosed
	}

	next, err := w.buildOffer(item)
	if err != nil {
		return err
	}

	// ICCCM asks owners to claim a selection with a real server timestamp
	// instead of CurrentTime, so that competing claims can be ordered.
	ts, err := w.serverTime(ctx)
	if err != nil {
		return err
	}
	next.at = ts

	// Publish the offer BEFORE claiming ownership. The moment we own the
	// selection a paste request can arrive, and it must never find an empty
	// offer. On failure we restore the previous one.
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return ErrClosed
	}
	prev := w.cur
	w.cur = next
	w.mu.Unlock()

	if err := w.claim(ts); err != nil {
		w.mu.Lock()
		w.cur = prev
		w.mu.Unlock()
		return err
	}
	return nil
}

// claim becomes the selection owner and verifies that it worked.
//
// SetSelectionOwner has no reply and silently loses if another client claimed
// the selection with a later timestamp, so we read the owner back instead of
// trusting the request.
func (w *Writer) claim(ts xproto.Timestamp) error {
	if err := xproto.SetSelectionOwnerChecked(w.conn, w.win, w.atoms.clipboard, ts).Check(); err != nil {
		return fmt.Errorf("x11: set selection owner: %w", err)
	}
	r, err := xproto.GetSelectionOwner(w.conn, w.atoms.clipboard).Reply()
	if err != nil {
		return fmt.Errorf("x11: get selection owner: %w", err)
	}
	if r.Owner != w.win {
		return errors.New("x11: another client took the clipboard before we could own it")
	}
	return nil
}

// serverTime asks the X server what time it is.
//
// There is no "get time" request in X11. The standard trick is to append zero
// bytes to a property on our own window: nothing changes, but the server still
// emits a PropertyNotify stamped with its current time, which the event loop
// hands back to us through tsWait.
func (w *Writer) serverTime(ctx context.Context) (xproto.Timestamp, error) {
	ch := make(chan xproto.Timestamp, 1)
	w.mu.Lock()
	w.tsWait = ch
	w.mu.Unlock()
	defer func() {
		w.mu.Lock()
		w.tsWait = nil
		w.mu.Unlock()
	}()

	err := xproto.ChangePropertyChecked(w.conn, xproto.PropModeAppend, w.win,
		w.atoms.tsProp, xproto.AtomString, 8, 0, nil).Check()
	if err != nil {
		return 0, fmt.Errorf("x11: request server time: %w", err)
	}

	select {
	case t := <-ch:
		return t, nil
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-w.done:
		return 0, ErrClosed
	case <-time.After(serverTimeout):
		return 0, errors.New("x11: timed out waiting for the X server")
	}
}

// buildOffer decides which formats we advertise for item.
// The caller must hold writeMu.
func (w *Writer) buildOffer(item domain.ClipItem) (*offer, error) {
	o := &offer{targets: make(map[xproto.Atom]target)}
	add := func(a, typ xproto.Atom, data []byte) {
		o.order = append(o.order, a)
		o.targets[a] = target{typ: typ, data: data}
	}

	switch item.Type() {
	case domain.ClipText:
		// Different toolkits ask for text under different names, and a paste
		// silently does nothing if we do not know the one it asked for. These
		// four cover GTK, Qt, Electron, Firefox and legacy X applications.
		txt := item.Payload()
		add(w.atoms.utf8, w.atoms.utf8, txt)
		add(w.atoms.textUTF8, w.atoms.textUTF8, txt)
		add(w.atoms.textPlain, w.atoms.textPlain, txt)
		add(xproto.AtomString, xproto.AtomString, toLatin1(txt))

	case domain.ClipImage:
		// Many applications only paste PNG, while some phones save screenshots
		// as JPEG. Offer a PNG copy as well, next to the untouched original.
		// Converting takes seconds for a photo, so it runs in the background
		// and must not delay taking ownership.
		if item.MIME() == "image/jpeg" {
			o.order = append(o.order, w.atoms.png)
			o.targets[w.atoms.png] = target{
				typ:  w.atoms.png,
				lazy: w.startConversion(item.Payload()),
			}
		}
		// The original keeps the MIME type the domain detected.
		a, err := w.mimeAtom(item.MIME())
		if err != nil {
			return nil, err
		}
		add(a, a, item.Payload())

	default:
		return nil, fmt.Errorf("x11: unsupported clip type %q", item.Type())
	}
	return o, nil
}

// mimeAtom interns a MIME type, caching the result. The caller must hold writeMu.
func (w *Writer) mimeAtom(mime string) (xproto.Atom, error) {
	if a, ok := w.mimeAtoms[mime]; ok {
		return a, nil
	}
	got, err := w.intern(mime)
	if err != nil {
		return 0, err
	}
	w.mimeAtoms[mime] = got[0]
	return got[0], nil
}

// toLatin1 converts UTF-8 to ISO-8859-1 for the legacy STRING target.
//
// STRING is defined as Latin-1, so characters outside that range cannot be
// represented and become '?'. Modern applications ask for UTF8_STRING and never
// see this; it only exists so that very old programs paste something sensible.
func toLatin1(utf8 []byte) []byte {
	out := make([]byte, 0, len(utf8))
	for _, r := range string(utf8) {
		if r <= 0xff {
			out = append(out, byte(r))
		} else {
			out = append(out, '?')
		}
	}
	return out
}

// Close releases the selection and the X connection. It is safe to call twice.
func (w *Writer) Close() error {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return nil
	}
	w.closed = true
	w.cur = nil
	w.transfers = make(map[transferKey]*transfer)
	w.mu.Unlock()

	// Closing the connection makes WaitForEvent return, which ends the loop.
	w.conn.Close()
	<-w.done
	return nil
}

// loop is the event loop. It runs until the connection closes.
func (w *Writer) loop() {
	defer close(w.done)
	for {
		ev, xerr := w.conn.WaitForEvent()
		if ev == nil && xerr == nil {
			return // connection closed
		}
		if xerr != nil {
			// Typically BadWindow because a requester vanished mid-paste. That is
			// routine on a desktop and nothing we can act on.
			w.log.Debug("x11 protocol error", "err", xerr)
			continue
		}

		switch e := ev.(type) {
		case xproto.SelectionRequestEvent:
			w.onRequest(e)
		case xproto.SelectionClearEvent:
			w.onClear(e)
		case xfixes.SelectionNotifyEvent:
			w.onOwnerChange(e)
		case xproto.SelectionNotifyEvent:
			w.onConverted(e)
		case xproto.PropertyNotifyEvent:
			w.onProperty(e)
		}
	}
}

// onRequest answers a paste: another program wants our selection in some format.
func (w *Writer) onRequest(e xproto.SelectionRequestEvent) {
	// Clients written before ICCCM leave Property as None and expect the answer
	// in a property named after the target.
	prop := e.Property
	if prop == xproto.AtomNone {
		prop = e.Target
	}

	w.mu.Lock()
	cur := w.cur
	w.mu.Unlock()

	// Refusal is expressed by replying with Property = None.
	if cur == nil || e.Selection != w.atoms.clipboard {
		w.reply(e, xproto.AtomNone)
		return
	}

	switch e.Target {
	case w.atoms.targets:
		// "What formats do you have?" Programs ask this first to pick the best.
		list := append([]xproto.Atom{w.atoms.targets, w.atoms.timestamp}, cur.order...)
		buf := make([]byte, 4*len(list))
		for i, a := range list {
			xgb.Put32(buf[4*i:], uint32(a))
		}
		xproto.ChangeProperty(w.conn, xproto.PropModeReplace, e.Requestor, prop,
			xproto.AtomAtom, 32, uint32(len(list)), buf)
		w.reply(e, prop)

	case w.atoms.timestamp:
		buf := make([]byte, 4)
		xgb.Put32(buf, uint32(cur.at))
		xproto.ChangeProperty(w.conn, xproto.PropModeReplace, e.Requestor, prop,
			xproto.AtomInteger, 32, 1, buf)
		w.reply(e, prop)

	default:
		// MULTIPLE (batched requests) is deliberately unsupported: it is rare,
		// and refusing it is explicitly allowed. Clients fall back to single
		// requests.
		t, ok := cur.targets[e.Target]
		if !ok {
			w.reply(e, xproto.AtomNone)
			return
		}
		if t.lazy == nil {
			w.sendData(e, prop, t)
			return
		}
		// Answer later, so that the event loop keeps serving other requests.
		go w.sendConverted(e, prop, t)
	}
}

// sendData delivers one format, directly if it fits in a request and through
// INCR otherwise.
func (w *Writer) sendData(e xproto.SelectionRequestEvent, prop xproto.Atom, t target) {
	if len(t.data) <= w.maxChunk {
		xproto.ChangeProperty(w.conn, xproto.PropModeReplace, e.Requestor, prop,
			t.typ, 8, uint32(len(t.data)), t.data)
		w.reply(e, prop)
		return
	}

	// INCR handshake. Order matters: the transfer must be registered and the
	// event mask set BEFORE we tell the requester to start, because it may
	// delete the property (our cue to send chunk 1) immediately.
	w.mu.Lock()
	w.transfers[transferKey{e.Requestor, prop}] = &transfer{
		data: t.data, typ: t.typ, lastActive: time.Now(),
	}
	w.mu.Unlock()

	// We need PropertyNotify events from the *requester's* window to see it
	// delete the property. Event masks are per client, so this does not disturb
	// the requester's own subscriptions.
	xproto.ChangeWindowAttributes(w.conn, e.Requestor, xproto.CwEventMask,
		[]uint32{xproto.EventMaskPropertyChange})

	// The announcement carries a lower bound of the total size, as a hint.
	size := make([]byte, 4)
	xgb.Put32(size, uint32(len(t.data)))
	xproto.ChangeProperty(w.conn, xproto.PropModeReplace, e.Requestor, prop,
		w.atoms.incr, 32, 1, size)
	w.reply(e, prop)
}

// onProperty handles PropertyNotify events. There are two interesting kinds:
// the server time probe on our own window, and a requester deleting the
// property of an INCR transfer (its way of saying "send the next chunk").
func (w *Writer) onProperty(e xproto.PropertyNotifyEvent) {
	if e.Window == w.win && e.Atom == w.atoms.tsProp {
		w.mu.Lock()
		ch := w.tsWait
		w.mu.Unlock()
		if ch != nil {
			select {
			case ch <- e.Time:
			default: // a stale probe; the waiter already has its answer
			}
		}
		return
	}

	if e.Window == w.win && e.Atom == w.atoms.selProp {
		if e.State == xproto.PropertyNewValue && w.receiving {
			w.onChunk()
		}
		return
	}

	// Our own ChangeProperty calls also generate NewValue events on the
	// requester's window. Only deletions are relevant.
	if e.State != xproto.PropertyDelete {
		return
	}

	key := transferKey{e.Window, e.Atom}
	w.mu.Lock()
	tr, ok := w.transfers[key]
	if !ok {
		w.mu.Unlock()
		return
	}
	tr.lastActive = time.Now()

	var chunk []byte
	finished := tr.off >= len(tr.data)
	if finished {
		// A zero-length property is the protocol's end-of-transfer marker.
		delete(w.transfers, key)
	} else {
		end := tr.off + w.maxChunk
		if end > len(tr.data) {
			end = len(tr.data)
		}
		chunk = tr.data[tr.off:end]
		tr.off = end
	}
	w.mu.Unlock()

	xproto.ChangeProperty(w.conn, xproto.PropModeReplace, e.Window, e.Atom,
		tr.typ, 8, uint32(len(chunk)), chunk)

	if finished {
		w.stopWatching(e.Window)
	}
}

// onClear handles losing the selection: someone else copied something.
func (w *Writer) onClear(e xproto.SelectionClearEvent) {
	if e.Selection != w.atoms.clipboard {
		return
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	// A clear stamped earlier than our own claim belongs to a previous ownership
	// that we have already replaced; honouring it would throw away fresh data.
	// The signed subtraction keeps the comparison correct when the 32-bit
	// millisecond server clock wraps (about every 49 days).
	if w.cur != nil && int32(e.Time-w.cur.at) >= 0 {
		w.cur = nil // free the memory, a screenshot can be tens of MiB
	}
}

// reply tells the requester the conversion is finished. prop == AtomNone means
// "refused".
func (w *Writer) reply(e xproto.SelectionRequestEvent, prop xproto.Atom) {
	ev := xproto.SelectionNotifyEvent{
		Time:      e.Time,
		Requestor: e.Requestor,
		Selection: e.Selection,
		Target:    e.Target,
		Property:  prop,
	}
	xproto.SendEvent(w.conn, false, e.Requestor, 0, string(ev.Bytes()))
}

// stopWatching undoes the event subscription we added for an INCR transfer.
func (w *Writer) stopWatching(win xproto.Window) {
	xproto.ChangeWindowAttributes(w.conn, win, xproto.CwEventMask, []uint32{0})
}

// sweepLoop reaps INCR transfers whose requester went silent.
func (w *Writer) sweepLoop() {
	t := time.NewTicker(sweepInterval)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			w.sweep(time.Now())
		case <-w.done:
			return
		}
	}
}

func (w *Writer) sweep(now time.Time) {
	var stale []xproto.Window

	w.mu.Lock()
	for k, tr := range w.transfers {
		if now.Sub(tr.lastActive) > transferIdleTimeout {
			delete(w.transfers, k)
			stale = append(stale, k.win)
		}
	}
	w.mu.Unlock()

	for _, win := range stale {
		w.log.Debug("dropping stalled INCR transfer", "window", win)
		w.stopWatching(win)
	}
}

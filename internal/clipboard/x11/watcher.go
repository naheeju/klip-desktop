package x11

import (
	"context"
	"errors"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xfixes"
	"github.com/jezek/xgb/xproto"
	"github.com/naheeju/klip-desktop/clip"
	"github.com/naheeju/klip-desktop/domain"
)

var _ clip.ClipboardSource = (*Writer)(nil)

// initWatch asks XFixes to tell us whenever the clipboard changes owner. It
// runs before the event loop starts, because registering an extension is not
// something to do while events are being decoded.
func (w *Writer) initWatch() error {
	if err := xfixes.Init(w.conn); err != nil {
		return err
	}
	// The version handshake is mandatory before any other XFixes request.
	if _, err := xfixes.QueryVersion(w.conn, 5, 0).Reply(); err != nil {
		return err
	}
	return xfixes.SelectSelectionInputChecked(w.conn, w.win, w.atoms.clipboard,
		xfixes.SelectionEventMaskSetSelectionOwner).Check()
}

// Watch reports text and images copied by other programs until ctx is cancelled.
func (w *Writer) Watch(ctx context.Context, onCopy func(domain.ClipItem)) error {
	if w.watchErr != nil {
		return w.watchErr
	}
	for {
		select {
		case item := <-w.copies:
			onCopy(item)
		case <-ctx.Done():
			return nil
		case <-w.done:
			return errors.New("x11: connection closed")
		}
	}
}

// onOwnerChange asks the new owner which formats it has.
func (w *Writer) onOwnerChange(e xfixes.SelectionNotifyEvent) {
	w.incoming, w.receiving = nil, false // whatever was in flight is outdated
	// Our own writes must not be sent back to the phone.
	if e.Owner == w.win || e.Owner == xproto.WindowNone {
		return
	}
	w.convert(w.atoms.targets, e.SelectionTimestamp)
}

func (w *Writer) convert(target xproto.Atom, at xproto.Timestamp) {
	xproto.ConvertSelection(w.conn, w.win, w.atoms.clipboard, target, w.atoms.selProp, at)
}

// onConverted handles the owner's answer: first the format list, then the data.
func (w *Writer) onConverted(e xproto.SelectionNotifyEvent) {
	if e.Property == xproto.AtomNone {
		return
	}
	r := w.takeProperty()
	if r == nil {
		return
	}
	switch {
	case e.Target == w.atoms.targets:
		w.chooseTarget(r.Value, e.Time)
	case r.Type == w.atoms.incr:
		// Taking the property told the owner to start sending chunks.
		w.incoming, w.receiving = nil, true
		w.incomingType = typeOf(e.Target, w.atoms.png)
	default:
		w.deliver(typeOf(e.Target, w.atoms.png), r.Value)
	}
}

// chooseTarget prefers text: office programs also offer a picture of the text.
func (w *Writer) chooseTarget(list []byte, at xproto.Timestamp) {
	offered := make(map[xproto.Atom]bool)
	for i := 0; i+4 <= len(list); i += 4 {
		offered[xproto.Atom(xgb.Get32(list[i:]))] = true
	}
	switch {
	case offered[w.atoms.utf8]:
		w.convert(w.atoms.utf8, at)
	case offered[w.atoms.png]:
		w.convert(w.atoms.png, at)
	}
}

// onChunk collects one piece of an INCR transfer. An empty piece ends it.
func (w *Writer) onChunk() {
	r := w.takeProperty()
	switch {
	case r == nil || len(w.incoming)+len(r.Value) > domain.MaxImageBytes:
		w.incoming, w.receiving = nil, false
	case len(r.Value) == 0:
		data := w.incoming
		w.incoming, w.receiving = nil, false
		w.deliver(w.incomingType, data)
	default:
		w.incoming = append(w.incoming, r.Value...)
	}
}

// takeProperty reads and deletes the property the owner wrote to.
func (w *Writer) takeProperty() *xproto.GetPropertyReply {
	r, err := xproto.GetProperty(w.conn, true, w.win, w.atoms.selProp,
		xproto.GetPropertyTypeAny, 0, domain.MaxImageBytes/4+1).Reply()
	if err != nil || r.BytesAfter > 0 {
		w.log.Debug("skipping clipboard content that cannot be read")
		return nil
	}
	return r
}

func (w *Writer) deliver(typ domain.ClipType, data []byte) {
	item, err := domain.NewClipItem(typ, data)
	if err != nil {
		return
	}
	// Never block the event loop: only the latest clip matters.
	select {
	case <-w.copies:
	default:
	}
	w.copies <- item
}

func typeOf(target, png xproto.Atom) domain.ClipType {
	if target == png {
		return domain.ClipImage
	}
	return domain.ClipText
}

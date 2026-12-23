package x11

import (
	"bytes"
	"image"
	"image/draw"
	"image/jpeg"
	"image/png"

	"github.com/jezek/xgb/xproto"
)

// conversion is a format that is still being produced. data and err may only be
// read after done is closed.
type conversion struct {
	done chan struct{}
	data []byte
	err  error
}

// convert starts turning a JPEG into a PNG and returns at once.
func (w *Writer) startConversion(src []byte) *conversion {
	c := &conversion{done: make(chan struct{})}
	go func() {
		defer close(c.done)
		c.data, c.err = jpegToPNG(src)
		if c.err != nil {
			w.log.Warn("could not convert the image to PNG", "err", c.err)
		}
	}()
	return c
}

// sendConverted waits for a conversion and then answers the paste request.
func (w *Writer) sendConverted(e xproto.SelectionRequestEvent, prop xproto.Atom, t target) {
	select {
	case <-t.lazy.done:
	case <-w.done:
		return
	}
	if t.lazy.err != nil {
		w.reply(e, xproto.AtomNone)
		return
	}
	w.sendData(e, prop, target{typ: t.typ, data: t.lazy.data})
}

// jpegToPNG re-encodes for paste targets that do not accept JPEG. Speed matters
// more than size here: the result only lives in memory.
func jpegToPNG(data []byte) ([]byte, error) {
	img, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	// The PNG encoder has no fast path for the YCbCr images that JPEG decodes
	// to. Converting to RGBA first roughly halves the total time.
	rgba := image.NewRGBA(img.Bounds())
	draw.Draw(rgba, rgba.Bounds(), img, img.Bounds().Min, draw.Src)

	var out bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&out, rgba); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

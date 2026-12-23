package ws

import (
	"context"

	"github.com/naheeju/klip-desktop/clip"
	"github.com/naheeju/klip-desktop/domain"
)

var _ clip.Publisher = (*Server)(nil)

// Publish sends a clip to every connected phone. A phone that cannot be
// reached is skipped: its connection is cleaned up by the keep-alive.
func (s *Server) Publish(ctx context.Context, item domain.ClipItem) {
	s.mu.Lock()
	phones := make([]*session, 0, len(s.byDevice))
	for _, c := range s.byDevice {
		phones = append(phones, c)
	}
	s.mu.Unlock()

	for _, c := range phones {
		var err error
		if item.Type() == domain.ClipImage {
			m := Message{V: protocolVersion, Type: typeImage, Len: item.Size(), Hash: item.Hash()}
			err = c.sendImage(ctx, m, item.Payload())
		} else {
			m := Message{V: protocolVersion, Type: typeText, Text: string(item.Payload()), Hash: item.Hash()}
			err = c.send(ctx, m)
		}
		if err != nil {
			s.log.Debug("could not send clip", "device", c.deviceID, "err", err)
		}
	}
}

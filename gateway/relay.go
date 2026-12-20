package main

import (
	"errors"
	"time"

	"github.com/gorilla/websocket"
	"reception/internal/transport"
)

type frame struct {
	typ  int
	data []byte
	err  error
}

func readFrames(c *websocket.Conn, done <-chan struct{}) <-chan frame {
	out := make(chan frame)
	go func() {
		for {
			typ, b, e := c.ReadMessage()
			select {
			case out <- frame{typ, b, e}:
			case <-done:
				return
			}
			if e != nil {
				return
			}
		}
	}()
	return out
}

// One reader per side, a single writer, no JSON decoder or message queue.
// Server pushes (including the first frame) need no client request.
func (r *relay) Serve(s *transport.Server, client *websocket.Conn) {
	done := make(chan struct{})
	defer close(done)
	fromWorker := readFrames(r.c, done)
	fromClient := readFrames(client, done)
	end := time.Now().Add(s.Lifetime)
	deadline := time.Now().Add(s.Timeout)
	timer := time.NewTimer(s.Timeout)
	defer timer.Stop()
	var sent time.Time
	finish := func(status int) {
		if !sent.IsZero() {
			s.Meter.Record(status, "WS", time.Since(sent))
			s.Meter.Slots.Release()
			sent = time.Time{}
		}
	}
	defer finish(499)
	write := func(dst *websocket.Conn, b []byte) error {
		limit := time.Now().Add(s.Timeout)
		if end.Before(limit) {
			limit = end
		}
		_ = dst.SetWriteDeadline(limit)
		return dst.WriteMessage(websocket.TextMessage, b)
	}
	for {
		if end.Before(deadline) {
			deadline = end
		}
		timer.Reset(time.Until(deadline))
		select {
		case <-timer.C:
			if !sent.IsZero() {
				finish(504)
				transport.CloseFor(client, 504)
			} else {
				transport.CloseWS(client, 1008, "session expired")
			}
			return
		case f := <-fromWorker:
			if f.err != nil {
				var closeErr *websocket.CloseError
				if errors.As(f.err, &closeErr) && closeErr.Code != 1006 && closeErr.Code != 1005 {
					if closeErr.Code == 1013 {
						s.Meter.Peer429.Add(1)
					}
					finish(transport.CloseStatus(closeErr.Code))
					transport.CloseWS(client, closeErr.Code, closeErr.Text)
				} else if errors.Is(f.err, websocket.ErrReadLimit) {
					finish(413)
					transport.CloseWS(client, 1009, "too large")
				} else {
					finish(502)
					transport.CloseFor(client, 502)
				}
				return
			}
			if f.typ != websocket.TextMessage {
				finish(502)
				transport.CloseWS(client, 1003, "text only")
				return
			}
			if write(client, f.data) != nil {
				return
			}
			finish(200)
			deadline = time.Now().Add(s.Idle)
		case f := <-fromClient:
			if f.err != nil {
				return
			}
			if f.typ != websocket.TextMessage {
				transport.CloseWS(client, 1003, "text only")
				return
			}
			if !sent.IsZero() {
				transport.CloseWS(client, 1008, "one at a time")
				return
			}
			if s.Stopping() {
				transport.CloseWS(client, 1001, "draining")
				return
			}
			if !s.Meter.Slots.Take() {
				s.Meter.Local429.Add(1)
				s.Meter.Record(429, "WS", 0)
				transport.CloseFor(client, 429)
				return
			}
			sent = time.Now()
			deadline = sent.Add(s.Timeout)
			if write(r.c, f.data) != nil {
				finish(502)
				transport.CloseFor(client, 502)
				return
			}
		}
	}
}

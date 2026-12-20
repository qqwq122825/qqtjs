//go:build customworker

// Package worker is the optional implementation boundary. No business code ships here.
package worker

import (
	"context"
	"net/http"

	"qqtjs/internal/transport"
)

const Name = "custom"

type Worker struct{}
type session struct{}

func New() transport.Backend { return Worker{} }

// HTTP handles one GET or POST. The empty implementation never falls back to mock data.
func (Worker) HTTP(ctx context.Context, method string, raw []byte) transport.Reply {
	return transport.Fail(http.StatusNotImplemented, "not_implemented")
}

// Open runs before the WS upgrade. Once implemented, create one state per connection:
//
//	state := &session{}
//	return &transport.Dialogue{Hello: firstFrame, Next: state.exchange}, 0
func (Worker) Open(ctx context.Context) (transport.Session, int) {
	return nil, http.StatusNotImplemented
}

// exchange handles a single application message. Return End=true for the final reply.
func (s *session) exchange(ctx context.Context, raw []byte) transport.Reply {
	return transport.Fail(http.StatusNotImplemented, "not_implemented")
}

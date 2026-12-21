//go:build !mockworker

// Package worker is the optional implementation boundary.
// Default build: in-process Apple ADI engine via cgo (no loopback upstream port).
package worker

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"time"

	"github.com/gorilla/websocket"

	"qqtjs/internal/profiling"
	"qqtjs/internal/transport"
)

const Name = "custom"

type Worker struct{}
type session struct {
	srv               *transport.Server
	wantStart, leased bool
	eng               engineSession
	d                 *transport.Dialogue
}

func New() transport.Backend { return Worker{} }

func engineUnavailable() transport.Reply {
	return transport.Fail(http.StatusServiceUnavailable, "engine_unavailable")
}

// HTTP handles the two single-shot endpoints in-process.
func (w Worker) HTTP(ctx context.Context, method string, raw []byte) transport.Reply {
	switch method {
	case http.MethodGet:
		b, err := engineInfo()
		if err != nil {
			return engineUnavailable()
		}
		return transport.Reply{Status: http.StatusOK, Body: b}
	case http.MethodPost:
		if code := validateIdentity(raw); code != "" {
			return transport.Fail(http.StatusBadRequest, code)
		}
		if err := ctx.Err(); err != nil {
			return transport.Fail(http.StatusGatewayTimeout, "timeout")
		}
		b, timing, err := engineHeadersMeasured(raw, profiling.Enabled(ctx))
		if err != nil {
			return engineUnavailable()
		}
		return transport.Reply{Status: http.StatusOK, Body: b, Compute: timing}
	default:
		return transport.Fail(http.StatusMethodNotAllowed, "method_not_allowed")
	}
}

// Open creates the in-process provisioning session; the first frame is the
// engine's initial message (server-first), then each exchange is one call.
func (w Worker) Open(ctx context.Context) (transport.Session, int) {
	if err := ctx.Err(); err != nil {
		return nil, http.StatusGatewayTimeout
	}
	eng, err := engineSessionOpen()
	if err != nil {
		return nil, http.StatusServiceUnavailable
	}
	hello := eng.Initial()
	if len(hello) == 0 {
		eng.Close()
		return nil, http.StatusBadGateway
	}
	s := &session{eng: eng}
	// Rust Session starts at Identifier; its first receive only validates and
	// stores Deferred<Device>. No VM allocation/start until the second frame.
	s.d = &transport.Dialogue{Hello: hello, Next: s.exchange, LightweightFirst: true}
	return s, 0
}

func (s *session) Serve(srv *transport.Server, c *websocket.Conn) {
	s.srv = srv
	defer s.closeEngine()
	s.d.Serve(srv, c)
}

func (s *session) Close() {
	if s.d != nil {
		s.d.Close()
	}
	s.closeEngine()
}

// Only the synchronous exchange owner can close a handle. On disconnect or
// timeout, cleanup (including native cancellation) precedes capacity release.
func (s *session) closeEngine() {
	if s.eng != nil {
		s.eng.Close()
		s.eng = nil
	}
	if s.leased {
		s.srv.Meter.EndWS()
		s.leased = false
		s.d.PendingVM = false
	}
}

func (s *session) exchange(ctx context.Context, raw []byte) transport.Reply {
	if err := ctx.Err(); err != nil {
		return transport.Fail(http.StatusGatewayTimeout, "timeout")
	}
	// The first nonterminal reply asks for start. A second nonterminal
	// reply is waiting for finish, which must use the same reservation.
	starting := s.wantStart
	if starting {
		if !s.srv.Meter.BeginWS() {
			s.srv.Meter.Local429.Add(1)
			return transport.Fail(http.StatusTooManyRequests, "ws_vm_busy")
		}
		s.leased = true
		s.wantStart = false
		s.d.StepTimeout = 0
		before := time.Now()
		defer func() { s.srv.Meter.Started(time.Since(before), ctx.Err() == context.DeadlineExceeded) }()
	}
	reply, closed, timing := engineStepMeasured(s.eng, raw, profiling.Enabled(ctx))
	if closed || reply == nil {
		s.closeEngine()
	} else if starting {
		s.d.PendingVM = true
	} else if !s.leased {
		s.wantStart = true
		s.d.StepTimeout = s.srv.WSStartTimeout
	}
	if reply == nil {
		return transport.Fail(http.StatusBadGateway, "engine_closed")
	}
	return transport.Reply{Status: http.StatusOK, Body: reply, End: closed, Compute: timing}
}

// validateIdentity checks the two-field request shape: identifier is base64 of
// 16 bytes, adi_pb is non-empty base64.
func validateIdentity(raw []byte) string {
	var p struct {
		Identifier string `json:"identifier"`
		AdiPb      string `json:"adi_pb"`
	}
	if err := json.Unmarshal(raw, &p); err != nil || p.Identifier == "" || p.AdiPb == "" {
		return "bad_json"
	}
	b, err := base64.StdEncoding.DecodeString(p.Identifier)
	if err != nil || len(b) != 16 {
		return "bad_identifier"
	}
	if _, err := base64.StdEncoding.DecodeString(p.AdiPb); err != nil {
		return "bad_adi_pb"
	}
	return ""
}

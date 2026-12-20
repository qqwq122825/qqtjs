//go:build customworker

// Package worker is the optional implementation boundary.
// Real implementation: stateless HTTP forwarding and a per-connection WS relay
// to the local anisette-server (v3 protocol) on loopback.
package worker

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/gorilla/websocket"

	"qqtjs/internal/transport"
)

const Name = "custom"

var (
	upstream = flag.String("upstream", envOr("QQTJS_UPSTREAM", "http://127.0.0.1:6972"), "local v3 compute upstream base URL (http://host:port)")
	client   = &http.Client{
		Transport: &http.Transport{
			MaxIdleConns:        64,
			MaxIdleConnsPerHost: 64,
			MaxConnsPerHost:     64,
			IdleConnTimeout:     90 * time.Second,
			DisableCompression:  true,
		},
	}
)

func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

type Worker struct{}
type session struct {
	up *websocket.Conn
	d  *transport.Dialogue
}

func New() transport.Backend { return Worker{} }

// HTTP handles the two single-shot endpoints by forwarding the raw request body.
func (w Worker) HTTP(ctx context.Context, method string, raw []byte) transport.Reply {
	base := strings.TrimRight(*upstream, "/")
	var req *http.Request
	var err error
	switch method {
	case http.MethodGet:
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, base+"/v3/client_info", nil)
	case http.MethodPost:
		if code := validateIdentity(raw); code != "" {
			return transport.Fail(http.StatusBadRequest, code)
		}
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, base+"/v3/get_headers", bytes.NewReader(raw))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
		}
	default:
		return transport.Fail(http.StatusMethodNotAllowed, "method_not_allowed")
	}
	if err != nil {
		return transport.Fail(http.StatusBadGateway, "upstream_request")
	}
	res, err := client.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || ctx.Err() == context.DeadlineExceeded {
			return transport.Fail(http.StatusGatewayTimeout, "upstream_timeout")
		}
		return transport.Fail(http.StatusBadGateway, "upstream_unavailable")
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 1<<16))
	if err != nil {
		return transport.Fail(http.StatusBadGateway, "upstream_read")
	}
	return transport.Reply{Status: res.StatusCode, Body: b}
}

// Open dials the local v3 provisioning session and consumes the server-first
// message (GiveIdentifier). The whole session stays on this one upstream conn.
func (w Worker) Open(ctx context.Context) (transport.Session, int) {
	u, err := url.Parse(*upstream)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, http.StatusBadGateway
	}
	scheme := "ws"
	if u.Scheme == "https" {
		scheme = "wss"
	}
	wsURL := scheme + "://" + u.Host + "/v3/provisioning_session"

	dialer := websocket.Dialer{HandshakeTimeout: 5 * time.Second}
	conn, _, err := dialer.DialContext(ctx, wsURL, nil)
	if err != nil {
		return nil, http.StatusBadGateway
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetReadDeadline(dl)
	}
	_, first, err := conn.ReadMessage()
	if err != nil {
		_ = conn.Close()
		return nil, http.StatusBadGateway
	}
	s := &session{up: conn}
	s.d = &transport.Dialogue{Hello: first, Next: s.exchange}
	return s, 0
}

// Serve delegates the transport loop (deadlines, slots, close codes) to the
// fixed Dialogue implementation and guarantees the upstream conn is closed.
func (s *session) Serve(srv *transport.Server, c *websocket.Conn) {
	defer s.up.Close()
	s.d.Serve(srv, c)
}

func (s *session) Close() {
	if s.d != nil {
		s.d.Close()
	}
	if s.up != nil {
		_ = s.up.Close()
	}
}

// exchange forwards one client message verbatim and returns the next upstream
// message. End is set once the upstream reply is terminal (not another prompt).
func (s *session) exchange(ctx context.Context, raw []byte) transport.Reply {
	if dl, ok := ctx.Deadline(); ok {
		_ = s.up.SetWriteDeadline(dl)
		_ = s.up.SetReadDeadline(dl)
	} else {
		_ = s.up.SetWriteDeadline(time.Now().Add(5 * time.Second))
		_ = s.up.SetReadDeadline(time.Now().Add(5 * time.Second))
	}
	if err := s.up.WriteMessage(websocket.TextMessage, raw); err != nil {
		return transport.Fail(http.StatusBadGateway, "upstream_write")
	}
	_, msg, err := s.up.ReadMessage()
	if err != nil {
		return transport.Fail(http.StatusBadGateway, "upstream_read")
	}
	return transport.Reply{Status: http.StatusOK, Body: msg, End: terminal(msg)}
}

// terminal reports whether the upstream result ends the session.
func terminal(msg []byte) bool {
	var p struct {
		Result string `json:"result"`
	}
	if json.Unmarshal(msg, &p) != nil {
		return false
	}
	switch p.Result {
	case "GiveIdentifier", "GiveStartProvisioningData", "GiveEndProvisioningData":
		return false
	}
	return true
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

//go:build !mockworker

package worker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"qqtjs/internal/transport"
)

// No native library, credentials, or external access. Only exercise lifetimes.
type fakeAdmission struct{ closes, starts atomic.Int64 }

func (f *fakeAdmission) HTTP(context.Context, string, []byte) transport.Reply {
	return transport.Reply{Status: 200}
}
func (f *fakeAdmission) Open(context.Context) (transport.Session, int) {
	s := &session{eng: &fakeNative{parent: f}}
	s.d = &transport.Dialogue{Hello: s.eng.Initial(), Next: s.exchange, LightweightFirst: true}
	return s, 0
}

type fakeNative struct {
	parent *fakeAdmission
	n      int
}

func (*fakeNative) Initial() []byte { return []byte("hello") }
func (e *fakeNative) Step(b []byte) ([]byte, bool) {
	e.n++
	if e.n == 2 {
		e.parent.starts.Add(1)
		if string(b) == "slow" {
			time.Sleep(150 * time.Millisecond)
		}
		if string(b) == "error" {
			return nil, true
		}
	}
	return []byte("ok"), e.n == 3
}
func (e *fakeNative) Close() { e.parent.closes.Add(1) }

func newFakeServer(t *testing.T, cfg transport.Config) (*transport.Server, *fakeAdmission, func() *websocket.Conn) {
	t.Helper()
	f := &fakeAdmission{}
	s := transport.New(cfg, f)
	srv := httptest.NewServer(s.Mux())
	t.Cleanup(srv.Close)
	return s, f, func() *websocket.Conn {
		t.Helper()
		c, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/v3/provisioning_session", nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		_ = c.SetReadDeadline(time.Now().Add(4 * time.Second))
		if _, v, err := c.ReadMessage(); err != nil || string(v) != "hello" {
			t.Fatalf("hello %s %v", v, err)
		}
		return c
	}
}
func frame(t *testing.T, c *websocket.Conn, b string) int {
	t.Helper()
	if err := c.WriteMessage(websocket.TextMessage, []byte(b)); err != nil {
		t.Fatal(err)
	}
	_, v, err := c.ReadMessage()
	if err == nil && string(v) == "ok" {
		return 200
	}
	var ce *websocket.CloseError
	if errors.As(err, &ce) {
		if ce.Code == 1013 && ce.Text != "retry_after=1" {
			t.Fatal(ce.Text)
		}
		return ce.Code
	}
	t.Fatalf("frame %s: %s %v", b, v, err)
	return 0
}
func waitRelease(t *testing.T, s *transport.Server) {
	t.Helper()
	until := time.Now().Add(time.Second)
	for s.Meter.Sessions.Used() != 0 || s.Meter.Slots.Used() != 0 {
		if time.Now().After(until) {
			t.Fatal("sessions/slots not released")
		}
		time.Sleep(time.Millisecond)
	}
}

// Same input can run against the old transport, which ignores new config fields.
func TestVMAdmissionComparison(t *testing.T) {
	cfg := transport.Config{Slots: 4, Sessions: 16, Message: 65536, Body: 16384, Idle: 2 * time.Second, Lifetime: time.Minute, Timeout: time.Second, QueueWait: 100 * time.Millisecond}
	if err := json.Unmarshal([]byte(`{"WSVMs":1}`), &cfg); err != nil {
		t.Fatal(err)
	}
	s, f, dial := newFakeServer(t, cfg)
	a, b := dial(), dial()
	for _, c := range []*websocket.Conn{a, b} {
		if frame(t, c, "id") != 200 {
			t.Fatal("identifier")
		}
	}
	if frame(t, a, "start") != 200 {
		t.Fatal("first start")
	}
	second := frame(t, b, "start")
	w := httptest.NewRecorder()
	s.Mux().ServeHTTP(w, httptest.NewRequest("POST", "/v3/get_headers", nil))
	t.Logf("starts_reaching_engine=%d second_start=%d concurrent_fake_post=%d", f.starts.Load(), second, w.Code)
	if frame(t, a, "finish") != 200 {
		t.Fatal("finish lost")
	}
	b.Close()
	a.Close()
	waitRelease(t, s)
	t.Logf("after_close sessions=%d slots=%d", s.Meter.Sessions.Used(), s.Meter.Slots.Used())
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	if second != 1013 || f.starts.Load() != 1 || s.Meter.VMStats().Live != 0 || s.Meter.VMStats().ResidentRejects != 1 || f.closes.Load() != 2 {
		t.Fatal("VM admission or release", s.Meter.VMStats())
	}
}

func TestVMIdleFailureAndDeadline(t *testing.T) {
	cfg := transport.Config{Slots: 2, Sessions: 16, WSVMs: 1, Message: 65536, Body: 16384, Idle: 3 * time.Second, WSVMIdle: time.Second, Lifetime: time.Minute, Timeout: 80 * time.Millisecond, WSStartTimeout: 900 * time.Millisecond, QueueWait: 100 * time.Millisecond}
	s, f, dial := newFakeServer(t, cfg)
	c := dial()
	if frame(t, c, "id") != 200 || s.Meter.VMStats().Live != 0 || frame(t, c, "slow") != 200 {
		t.Fatal("boot deadline override")
	}
	if s.Meter.VMStats().Live != 1 {
		t.Fatal("missing lease")
	}
	l := s.Meter.Limits()
	l.WSVMs = 0
	s.Meter.SetLimits(l)
	other := dial()
	if frame(t, other, "id") != 200 || frame(t, other, "start") != 1013 {
		t.Fatal("zero must deny")
	}
	if frame(t, c, "finish") != 200 {
		t.Fatal("must drain despite shrink")
	}
	waitRelease(t, s)
	l.WSVMs = 1
	s.Meter.SetLimits(l)
	c = dial()
	if frame(t, c, "id") != 200 || frame(t, c, "error") != 1011 {
		t.Fatal("error")
	}
	waitRelease(t, s)
	c = dial()
	if frame(t, c, "id") != 200 || frame(t, c, "start") != 200 {
		t.Fatal("lost capacity")
	}
	_ = c.SetReadDeadline(time.Now().Add(2200 * time.Millisecond))
	_, _, err := c.ReadMessage()
	var ce *websocket.CloseError
	if !errors.As(err, &ce) || ce.Code != 1008 {
		t.Fatal(err)
	}
	waitRelease(t, s)
	v := s.Meter.VMStats()
	if v.Live != 0 || v.Starting != 0 || v.Starts != 3 || v.StartTimeouts != 0 || v.Expired != 1 || f.closes.Load() != 4 {
		t.Fatal(v, f.closes.Load())
	}
	t.Logf("idle=1008 closed=%d live=%d warmup+start_max_ms=%.1f", f.closes.Load(), v.Live, v.SlowestMS)
	cfg.WSStartTimeout = 0
	s, _, dial = newFakeServer(t, cfg)
	c = dial()
	if frame(t, c, "id") != 200 || frame(t, c, "slow") != 4004 {
		t.Fatal("default step timeout")
	}
	waitRelease(t, s)
	if v := s.Meter.VMStats(); v.StartTimeouts != 1 || v.Live != 0 {
		t.Fatal(v)
	}
}

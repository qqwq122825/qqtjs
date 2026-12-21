package transport

import (
	"context"
	"errors"
	"github.com/gorilla/websocket"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Public in-process fake, never invokes a native engine or another host.
type lightFixture struct {
	light bool
	calls atomic.Int64
}

func (*lightFixture) HTTP(context.Context, string, []byte) Reply { return Reply{Status: 200} }
func (f *lightFixture) Open(context.Context) (Session, int) {
	return &Dialogue{Hello: []byte("hello"), LightweightFirst: f.light, Next: func(context.Context, []byte) Reply { f.calls.Add(1); return Reply{Status: 200, Body: []byte("ok")} }}, 0
}
func lightServer(t *testing.T, light bool) (*Server, *lightFixture, string) {
	t.Helper()
	f := &lightFixture{light: light}
	s := New(Config{Slots: 1, Sessions: 8, Message: 65536, Body: 16384, Timeout: time.Second, Idle: time.Second, Lifetime: time.Minute}, f)
	h := httptest.NewServer(s.Mux())
	t.Cleanup(h.Close)
	return s, f, "ws" + strings.TrimPrefix(h.URL, "http") + "/v3/provisioning_session"
}
func lightDial(t *testing.T, url string) *websocket.Conn {
	t.Helper()
	c, _, e := websocket.DefaultDialer.Dial(url, nil)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { c.Close() })
	c.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, b, e := c.ReadMessage()
	if e != nil || string(b) != "hello" {
		t.Fatal("hello", e)
	}
	return c
}
func lightCloseCode(t *testing.T, c *websocket.Conn, want int) {
	t.Helper()
	_, _, e := c.ReadMessage()
	var ce *websocket.CloseError
	if !errors.As(e, &ce) || ce.Code != want {
		t.Fatal("close", e, want)
	}
}
func lightIdle(t *testing.T, s *Server) {
	t.Helper()
	until := time.Now().Add(time.Second)
	for s.Meter.Sessions.Used() != 0 || s.Meter.WSLight.Used() != 0 {
		if time.Now().After(until) {
			t.Fatal("leaked admission", s.Meter.Sessions.Used(), s.Meter.WSLight.Used())
		}
		time.Sleep(time.Millisecond)
	}
}
func TestLightweightFirstBoundedRefusalAndMetrics(t *testing.T) {
	s, f, url := lightServer(t, true)
	n := 0
	for s.Meter.WSLight.Take() {
		n++
		if n > 8 {
			t.Fatal("unbounded")
		}
	}
	if n < 1 || n > 8 || s.Meter.Snapshot().WSLightLimit != n {
		t.Fatal("cap", n)
	}
	c := lightDial(t, url)
	c.WriteMessage(websocket.TextMessage, []byte("id"))
	lightCloseCode(t, c, 1013)
	c.Close()
	lightIdleUntilSessions(t, s)
	if f.calls.Load() != 0 || s.Meter.WSLightRejected.Load() != 1 || s.Meter.VMStats().SlotRejects != 0 || s.Meter.Slots.Used() != 0 {
		t.Fatal("wrong gate/counter")
	}
	w := httptest.NewRecorder()
	s.Meter.Stats(w, httptest.NewRequest("GET", "/api/stats", nil))
	if !strings.Contains(w.Body.String(), `"ws_light_rejected_total":1`) {
		t.Fatal(w.Body.String())
	}
	w = httptest.NewRecorder()
	s.Meter.Metrics(w, httptest.NewRequest("GET", "/metrics", nil))
	if !strings.Contains(w.Body.String(), "service_ws_light_rejected_total 1") {
		t.Fatal("metrics missing")
	}
	for i := 0; i < n; i++ {
		s.Meter.WSLight.Release()
	}
	lightIdle(t, s)
	t.Logf("light cap=%d;full =>1013;compute used=0/rejects=0;separate counters", n)
}
func lightIdleUntilSessions(t *testing.T, s *Server) {
	t.Helper()
	until := time.Now().Add(time.Second)
	for s.Meter.Sessions.Used() != 0 {
		if time.Now().After(until) {
			t.Fatal("sessions leak")
		}
		time.Sleep(time.Millisecond)
	}
}
func TestLightweightFirstLegacyDefaultAndBinaryFrame(t *testing.T) {
	s, f, url := lightServer(t, false)
	s.Meter.Slots.Take()
	c := lightDial(t, url)
	c.WriteMessage(websocket.TextMessage, []byte("id"))
	lightCloseCode(t, c, 1013)
	c.Close()
	lightIdle(t, s)
	if f.calls.Load() != 0 || s.Meter.WSLightRejected.Load() != 0 || s.Meter.VMStats().SlotRejects != 1 {
		t.Fatal("legacy gate changed")
	}
	s.Meter.Slots.Release()
	s, f, url = lightServer(t, true)
	c = lightDial(t, url)
	c.WriteMessage(websocket.BinaryMessage, []byte("id"))
	lightCloseCode(t, c, 1003)
	c.Close()
	lightIdle(t, s)
	if f.calls.Load() != 0 || s.Meter.Slots.Used() != 0 {
		t.Fatal("invalid frame admitted")
	}
}
func TestLightweightFirstSessionAndIPAdmission(t *testing.T) {
	s, _, url := lightServer(t, true)
	l := s.Meter.Limits()
	l.Sessions = 1
	s.Meter.SetLimits(l)
	c := lightDial(t, url)
	c2, r, e := websocket.DefaultDialer.Dial(url, nil)
	if c2 != nil {
		c2.Close()
	}
	if e == nil || r == nil || r.StatusCode != 429 {
		t.Fatal("sessions bypass", e)
	}
	if r != nil {
		r.Body.Close()
	}
	c.Close()
	lightIdle(t, s)
	denied := New(s.Config, &lightFixture{light: true})
	denied.Permit = func(*http.Request) bool { return false }
	h := httptest.NewServer(denied.Mux())
	t.Cleanup(h.Close)
	deniedURL := "ws" + strings.TrimPrefix(h.URL, "http") + "/v3/provisioning_session"
	c2, r, e = websocket.DefaultDialer.Dial(deniedURL, nil)
	if c2 != nil {
		c2.Close()
	}
	if e == nil || r == nil || r.StatusCode != 403 {
		t.Fatal("IP bypass", e)
	}
	if r != nil {
		r.Body.Close()
	}
	if denied.Meter.WSLight.Used() != 0 {
		t.Fatal("IP took gate")
	}
}
func TestLightweightGateWaitReleaseCancelTimeoutAndDrain(t *testing.T) {
	s, _, _ := lightServer(t, true)
	gate := &s.Meter.WSLight
	n := 0
	for gate.Take() {
		n++
	}
	defer func() {
		for gate.Used() > 0 {
			gate.Release()
		}
	}()
	if s.waitGate(context.Background(), time.Now().Add(10*time.Millisecond), gate) {
		t.Fatal("timeout admitted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if s.waitGate(ctx, time.Now().Add(time.Second), gate) {
		t.Fatal("cancel admitted")
	}
	done := make(chan bool, 1)
	go func() { done <- s.waitGate(context.Background(), time.Now().Add(time.Second), gate) }()
	gate.Release()
	if !<-done || gate.Used() != int64(n) {
		t.Fatal("lost release")
	}
	go func() { done <- s.waitGate(s.drain, time.Now().Add(time.Second), gate) }()
	s.stopping.Store(true)
	gate.Notify()
	select {
	case ok := <-done:
		if ok {
			t.Fatal("drain admitted")
		}
	case <-time.After(time.Second):
		t.Fatal("drain stuck")
	}
}
func TestLightweightGateParallelNoOversubscription(t *testing.T) {
	s, _, _ := lightServer(t, true)
	cap := s.Meter.Snapshot().WSLightLimit
	var wg sync.WaitGroup
	var live, peak, done atomic.Int64
	for i := 0; i < 128; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if !s.waitGate(context.Background(), time.Now().Add(3*time.Second), &s.Meter.WSLight) {
				return
			}
			n := live.Add(1)
			for {
				old := peak.Load()
				if n <= old || peak.CompareAndSwap(old, n) {
					break
				}
			}
			time.Sleep(100 * time.Microsecond)
			live.Add(-1)
			s.Meter.WSLight.Release()
			done.Add(1)
		}()
	}
	wg.Wait()
	if done.Load() != 128 || peak.Load() > int64(cap) || s.Meter.WSLight.Used() != 0 || s.Meter.Slots.Used() != 0 {
		t.Fatal("parallel limit", done.Load(), peak.Load(), cap)
	}
	t.Logf("128 lightweight handoffs;peak=%d cap=%d;no compute tickets or leaks", peak.Load(), cap)
}

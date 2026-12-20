package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"reception/internal/compute"
	"reception/internal/transport"
)

func config() transport.Config {
	return transport.Config{Slots: 4, Sessions: 4, Connections: 32, Body: 16384, Message: 65536, Memory: 256, Timeout: time.Second, Idle: 2 * time.Second, Lifetime: 3 * time.Second}
}
func edge(t *testing.T, upstream string, c transport.Config) (string, *transport.Server) {
	t.Helper()
	p := newProxy(upstream, c)
	s := transport.New(c, p)
	ctx, cancel := context.WithCancel(context.Background())
	s.Meter.Start(ctx, p.fetch)
	h := httptest.NewServer(s.Mux())
	t.Cleanup(func() { cancel(); h.Close(); p.client.CloseIdleConnections(); p.stats.CloseIdleConnections() })
	return h.URL, s
}
func pair(t *testing.T, c transport.Config) (string, *transport.Server, *transport.Server) {
	w := compute.Worker{Name: "test", Run: func(_ context.Context, a, b int32, n int) (int64, bool) { return int64(a)*2 + int64(b), true }}
	s := transport.New(config(), w)
	ctx, cancel := context.WithCancel(context.Background())
	s.Meter.Start(ctx, nil)
	h := httptest.NewServer(s.Mux())
	t.Cleanup(func() { cancel(); h.Close() })
	addr, e := edge(t, h.URL, c)
	return addr, e, s
}
func dial(t *testing.T, addr string) *websocket.Conn {
	t.Helper()
	c, _, err := websocket.DefaultDialer.Dial("ws"+addr[4:]+"/v3/provisioning_session", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	return c
}
func read(t *testing.T, c *websocket.Conn) string {
	t.Helper()
	typ, b, e := c.ReadMessage()
	if e != nil || typ != 1 {
		t.Fatalf("read %d: %v", typ, e)
	}
	return string(b)
}
func write(t *testing.T, c *websocket.Conn, s string) {
	t.Helper()
	if e := c.WriteMessage(1, []byte(s)); e != nil {
		t.Fatal(e)
	}
}
func closed(t *testing.T, c *websocket.Conn, code int) {
	t.Helper()
	_, _, err := c.ReadMessage()
	if !websocket.IsCloseError(err, code) {
		t.Fatalf("expected close %d; got %v", code, err)
	}
}
func post(t *testing.T, addr, raw string, want int) string {
	t.Helper()
	r, e := http.Post(addr+"/v3/get_headers", "application/json", strings.NewReader(raw))
	if e != nil {
		t.Fatal(e)
	}
	defer r.Body.Close()
	b, err := io.ReadAll(r.Body)
	if err != nil || r.StatusCode != want || r.Header.Get("Cache-Control") != "no-store" || want == 429 && r.Header.Get("Retry-After") != "1" {
		t.Fatalf("HTTP %d %v %s %v", r.StatusCode, r.Header, b, err)
	}
	return string(b)
}
func TestFlatHTTPAndBackpressure(t *testing.T) {
	addr, e, w := pair(t, config())
	const raw = `{"id":"Aa<>","blob":"中文测试"}`
	var got map[string]any
	if json.Unmarshal([]byte(post(t, addr, raw, 200)), &got) != nil || len(got) != 3 || got["X-Field-A"] != "Aa<>" || got["X-Field-B"] != "中文测试" || got["result"] == nil {
		t.Fatal(got)
	}
	r, err := http.Get(addr + "/v3/client_info")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	if string(b) != `{"a":"sample-a","b":"sample-b"}` {
		t.Fatal(string(b))
	}
	post(t, addr, `{"id":"x","id":"y","blob":"z"}`, 400)
	post(t, addr, `{"id":"x","Blob":"z"}`, 400)
	post(t, addr, strings.Repeat("x", 16385), 413)
	post(t, addr, `{"id":"x","blob":"z","iterations":10000001}`, 400)
	post(t, addr, `{"id":"x","blob":"z","delay_ms":3001}`, 400)
	for _, s := range []*transport.Server{e, w} {
		for i := 0; i < s.Slots; i++ {
			if !s.Meter.Slots.Take() {
				t.Fatal("leaked slot")
			}
		}
		post(t, addr, raw, 429)
		for i := 0; i < s.Slots; i++ {
			s.Meter.Slots.Release()
		}
		post(t, addr, raw, 200)
	}
}
func TestStateIsPerConnection(t *testing.T) {
	addr, e, w := pair(t, config())
	a, b := dial(t, addr), dial(t, addr)
	for _, c := range []*websocket.Conn{a, b} {
		if read(t, c) != `{"X-Field-A":"demo-07","step":"S1"}` {
			t.Fatal("no greeting")
		}
	}
	for i, c := range []*websocket.Conn{a, b} {
		write(t, c, `{"step":"F1","X-Field-B":"`+[]string{"x", "y"}[i]+`"}`)
		if !strings.Contains(read(t, c), `"step":"S2"`) {
			t.Fatal("no S2")
		}
	}
	results := make([]float64, 2)
	for i, c := range []*websocket.Conn{a, b} {
		write(t, c, `{"step":"F2","X-Field-C":"z"}`)
		var out map[string]any
		if json.Unmarshal([]byte(read(t, c)), &out) != nil || len(out) != 5 || out["X-Field-B"] != []string{"x", "y"}[i] || out["step"] != "S3" {
			t.Fatal(out)
		}
		results[i] = out["result"].(float64)
		closed(t, c, 1000)
	}
	if results[1]-results[0] != 2 {
		t.Fatalf("F2 did not consume F1: %v", results)
	}
	for deadline := time.Now().Add(time.Second); e.Meter.Sessions.Used()+w.Meter.Sessions.Used() != 0; {
		if time.Now().After(deadline) {
			t.Fatal("session leak")
		}
		time.Sleep(time.Millisecond)
	}
}
func TestWSLimits(t *testing.T) {
	c := config()
	c.Sessions = 1
	c.Idle = 200 * time.Millisecond
	addr, _, _ := pair(t, c)
	first := dial(t, addr)
	read(t, first)
	_, res, err := websocket.DefaultDialer.Dial("ws"+addr[4:]+"/v3/provisioning_session", nil)
	if err == nil || res == nil || res.StatusCode != 429 || res.Header.Get("Retry-After") != "1" {
		t.Fatal("session limit")
	}
	res.Body.Close()
	closed(t, first, 1008)
}
func TestWSInvalidFrames(t *testing.T) {
	addr, _, worker := pair(t, config())
	for _, tt := range []struct {
		typ  int
		msg  string
		code int
	}{
		{1, `{"step":"F2","X-Field-C":"z"}`, 1008},
		{1, `{"step":"F1","x-field-b":"x"}`, 1008},
		{2, "binary", 1003}, {1, strings.Repeat("x", 65537), 1009},
	} {
		c := dial(t, addr)
		read(t, c)
		_ = c.WriteMessage(tt.typ, []byte(tt.msg))
		closed(t, c, tt.code)
	}
	for i := 0; i < worker.Slots; i++ {
		worker.Meter.Slots.Take()
	}
	c := dial(t, addr)
	read(t, c)
	write(t, c, `{"step":"F1","X-Field-B":"a"}`)
	closed(t, c, 1013)
	for i := 0; i < worker.Slots; i++ {
		worker.Meter.Slots.Release()
	}
}
func TestTimeoutAndOffline(t *testing.T) {
	c := config()
	c.Timeout = 100 * time.Millisecond
	addr, _, _ := pair(t, c)
	post(t, addr, `{"id":"a","blob":"b","delay_ms":350}`, 504)
	ws := dial(t, addr)
	read(t, ws)
	write(t, ws, `{"step":"F1","X-Field-B":"b","delay_ms":300}`)
	closed(t, ws, 4004)
	h := httptest.NewServer(http.NotFoundHandler())
	h.Close()
	offline, _ := edge(t, h.URL, c)
	post(t, offline, `{}`, 502)
}
func TestOpaqueAlternateBackend(t *testing.T) {
	// Unfamiliar names, whitespace, escaped characters and order must survive both directions.
	const hello = " { \"X-Field-A\" : \"MiXeD\", \"new\": [3, 2] } "
	const frame = "  { \"X-Field-C\": { \"nested\":true }, \"X-Field-B\":42 }\n"
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v3/provisioning_session" {
			up := websocket.Upgrader{}
			c, err := up.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer c.Close()
			_ = c.WriteMessage(1, []byte(hello))
			_, b, e := c.ReadMessage()
			if e == nil {
				_ = c.WriteMessage(1, b)
			}
			return
		}
		_, _ = io.Copy(w, r.Body)
	}))
	defer h.Close()
	addr, _ := edge(t, h.URL, config())
	if post(t, addr, frame, 200) != frame {
		t.Fatal("POST rewritten")
	}
	c := dial(t, addr)
	if read(t, c) != hello {
		t.Fatal("server push rewritten")
	}
	write(t, c, frame)
	if read(t, c) != frame {
		t.Fatal("frame rewritten")
	}
}
func TestFragmentAndPing(t *testing.T) {
	addr, _, _ := pair(t, config())
	dialer := websocket.Dialer{WriteBufferSize: 128}
	c, _, err := dialer.Dial("ws"+addr[4:]+"/v3/provisioning_session", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	read(t, c)
	pong := false
	c.SetPongHandler(func(s string) error { pong = s == "ping"; return nil })
	if err = c.WriteControl(websocket.PingMessage, []byte("ping"), time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	v := strings.Repeat("Ab", 3500)
	write(t, c, `{"step":"F1","X-Field-B":"`+v+`"}`)
	if msg := read(t, c); !strings.Contains(msg, v) || !pong {
		t.Fatal("fragment or ping/pong failed")
	}
}

func TestNoEdgeAdmission(t *testing.T) {
	c := config()
	c.Slots = 0
	c.Sessions = 0
	if err := c.Validate(true); err != nil {
		t.Fatal(err)
	}
	if c.Validate(false) == nil {
		t.Fatal("unbounded Worker accepted")
	}
	addr, e, w := pair(t, c)
	// Simulate already-accounted operations beyond the previous 2048 / 512 thresholds.
	for i := 0; i < 4096; i++ {
		if !e.Meter.Slots.Take() || !e.Meter.Sessions.Take() {
			t.Fatal("blocked at", i)
		}
	}
	const raw = `{"id":"demo-07","blob":"sample-data"}`
	post(t, addr, raw, 200)
	ws := dial(t, addr)
	read(t, ws)
	write(t, ws, `{"step":"F1","X-Field-B":"b"}`)
	read(t, ws)
	write(t, ws, `{"step":"F2","X-Field-C":"c"}`)
	read(t, ws)
	closed(t, ws, 1000)
	for i := 0; i < 4096; i++ {
		e.Meter.Slots.Release()
		e.Meter.Sessions.Release()
	}
	for i := 0; i < w.Slots; i++ {
		w.Meter.Slots.Take()
	}
	post(t, addr, raw, 429)
	for i := 0; i < w.Slots; i++ {
		w.Meter.Slots.Release()
	}
	if e.Meter.Local429.Load() != 0 || e.Meter.Peer429.Load() != 1 || w.Meter.Local429.Load() != 1 {
		t.Fatal("rejection attribution")
	}
	t.Log("count-only at simulated 4096: POST 200; WS S1/S2/S3; edge 429=0; forwarded Worker 429=1")
}

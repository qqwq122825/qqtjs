package transport

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"qqtjs/internal/monitor"
)

type holdingWorker struct {
	started chan struct{}
	release chan struct{}
}

func (b *holdingWorker) Open(context.Context) (Session, int) { return nil, 503 }
func (b *holdingWorker) HTTP(ctx context.Context, method string, _ []byte) Reply {
	if method == "POST" {
		close(b.started)
		select {
		case <-b.release:
		case <-ctx.Done():
		}
	}
	return Reply{Status: 200}
}

func TestLiveQueue(t *testing.T) {
	b := &holdingWorker{make(chan struct{}), make(chan struct{}, 1)}
	s := New(Config{Slots: 4, Sessions: 512, Timeout: 5 * time.Second}, b)
	mux := s.Mux()
	call := func(method string) int {
		w := httptest.NewRecorder()
		path := "/v3/client_info"
		if method == "POST" {
			path = "/v3/get_headers"
		}
		mux.ServeHTTP(w, httptest.NewRequest(method, path, nil))
		return w.Code
	}
	first := make(chan int, 1)
	go func() { first <- call("POST") }()
	defer close(b.release)
	select {
	case <-b.started:
	case <-time.After(time.Second):
		t.Fatal("no request started")
	}
	s.Meter.SetLimits(monitor.Limits{Slots: 1, Sessions: 1})
	start := time.Now()
	if code := call("GET"); code != 429 || time.Since(start) > 250*time.Millisecond {
		t.Fatal("immediate", code, time.Since(start))
	}
	s.Meter.SetLimits(monitor.Limits{Slots: 1, Sessions: 1, QueueWait: 80 * time.Millisecond})
	start = time.Now()
	if code := call("GET"); code != 429 || time.Since(start) < 75*time.Millisecond || time.Since(start) > time.Second {
		t.Fatal("bounded", code, time.Since(start))
	}
	second := make(chan int, 1)
	s.Meter.SetLimits(monitor.Limits{Slots: 1, Sessions: 1, QueueWait: time.Second})
	go func() { second <- call("GET") }()
	select {
	case <-second:
		t.Fatal("did not wait")
	case <-time.After(20 * time.Millisecond):
	}
	s.Meter.SetLimits(monitor.Limits{Slots: 2, Sessions: 1})
	select {
	case code := <-second:
		if code != 200 {
			t.Fatal(code)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("limit increase did not admit waiter")
	}
	b.release <- struct{}{}
	if code := <-first; code != 200 || s.Meter.Slots.Used() != 0 {
		t.Fatal("interrupted or leaked", code)
	}
}

func TestPostBlockedByDrainingVMs(t *testing.T) {
	b := &holdingWorker{started: make(chan struct{}), release: make(chan struct{}, 1)}
	b.release <- struct{}{}
	cfg := Config{Slots: 1, Sessions: 8, WSVMs: 3, VM: monitor.VMBudget{Total: 4, WS: 1, Post: 1}, Body: 1024, Timeout: time.Second}
	s := New(cfg, b)
	for i := 0; i < 3; i++ {
		if !s.Meter.BeginWS() {
			t.Fatal(i)
		}
		s.Meter.Started(time.Millisecond, false)
	}
	cfg.Slots = 3
	cfg.WSVMs = 1
	s.Meter.SetLimits(cfg.Limits())
	if !s.Meter.BeginPost() {
		t.Fatal("one free")
	}
	request := func() *httptest.ResponseRecorder {
		r := httptest.NewRecorder()
		s.Mux().ServeHTTP(r, httptest.NewRequest("POST", "/v3/get_headers", nil))
		return r
	}
	r := request()
	if r.Code != 429 || r.Header().Get("Retry-After") != "1" || s.Meter.VMStats().BudgetRejects != 1 {
		t.Fatal(r.Code, r.Header())
	}
	s.Meter.EndPost()
	for i := 0; i < 3; i++ {
		s.Meter.EndWS()
	}
	if request().Code != 200 || s.Meter.VMStats().Posts != 0 {
		t.Fatal("not drained")
	}
	t.Log("HTTP 429 Retry-After: 1 during transition; 200 after drain")
}

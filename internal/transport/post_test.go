package transport

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"qqtjs/internal/monitor"
)

type timedFixture struct{ status int }

func (b timedFixture) Open(context.Context) (Session, int) { return nil, 503 }
func (b timedFixture) HTTP(ctx context.Context, method string, raw []byte) Reply {
	timing := monitor.TimeCompute(func() { time.Sleep(8 * time.Millisecond) })
	return Reply{Status: b.status, Body: []byte("fixture"), Compute: timing}
}

func TestPostTimingIncludesOnlyEngine(t *testing.T) {
	s := New(Config{Slots: 1, Body: 1024, Timeout: time.Second, QueueWait: time.Second}, timedFixture{200})
	s.Meter.Single = true
	mux := s.Mux()
	call := func(method, path string) int {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader("not-stored")))
		return w.Code
	}
	if !s.Meter.Slots.Take() {
		t.Fatal("setup slot")
	}
	time.AfterFunc(50*time.Millisecond, s.Meter.Slots.Release)
	if call("POST", "/v3/get_headers") != 200 {
		t.Fatal("POST failed")
	}
	p := s.Meter.Snapshot().PostTiming
	if p == nil || p.Count != 1 || p.Last < 7 || p.Queue < 35 || p.Total+0.01 < p.Last+p.Queue {
		t.Fatal(p)
	}
	t.Logf("wall=%.3fms thread=%.3fms queue=%.3fms handler=%.3fms", p.Last, p.CPU, p.Queue, p.Total)
	if call("GET", "/v3/client_info") != 200 {
		t.Fatal("GET failed")
	}
	for _, status := range []int{400, 429, 503, 504} {
		s.Backend = timedFixture{status}
		if call("POST", "/v3/get_headers") != status {
			t.Fatal("response changed")
		}
	}
	if s.Meter.Snapshot().PostTiming.Count != 1 {
		t.Fatal("errors/GET polluted window")
	}
	s.Backend = timedFixture{200}
	s.Timeout = time.Millisecond
	if call("POST", "/v3/get_headers") != 504 || s.Meter.Snapshot().PostTiming.Count != 1 {
		t.Fatal("late success counted")
	}
}

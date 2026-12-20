package monitor

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSample(t *testing.T) {
	m := new(Meter)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	m.Start(ctx, func(context.Context) *Node { return &Node{Max: 32} })
	for _, status := range []int{200, 429, 504, 400} {
		m.Record(status, "POST", 2*time.Millisecond)
	}
	m.Record(200, "WS", 25*time.Millisecond)
	end := time.Now().Add(3 * time.Second)
	for len(m.Snapshot().History) == 0 {
		if time.Now().After(end) {
			t.Fatal("sampler stuck")
		}
		time.Sleep(10 * time.Millisecond)
	}
	s := m.Snapshot()
	if s.R429 != .2 || s.R5 != .2 || s.P99 != 30 || s.HTTPP99 != 2 || s.Totals.Timeouts != 1 || s.Worker.Max != 32 || s.WSQPS <= 0 {
		t.Fatal(s)
	}
	want := Window{Completed: 5, Successful: 2, Rejected: 1, Other4: 1, Failed: 1, Timeouts: 1}
	if s.Window != want || s.History[0].Window != want {
		t.Fatalf("sample: %+v", s.Window)
	}
	if s.Node.delta(&s.Node) != (Window{}) {
		t.Fatal("old failures counted twice")
	}
	next := s.Node
	next.Local429++
	next.Peer429 += 2
	if next.delta(&s.Node) != (Window{LocalBusy: 1, PeerBusy: 2}) {
		t.Fatal("upgrade counts are not message completions")
	}
	w := httptest.NewRecorder()
	m.Metrics(w, nil)
	if !strings.Contains(w.Body.String(), "service_duration_seconds_count 5") {
		t.Fatal(w.Body.String())
	}
}

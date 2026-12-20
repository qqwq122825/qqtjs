package monitor

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestPostWindow(t *testing.T) {
	m := new(Meter)
	if m.Snapshot().PostTiming != nil {
		t.Fatal("invented sample")
	}
	for i := 1; i <= 130; i++ {
		v := time.Duration(i) * time.Millisecond
		m.RecordPost(ComputeTime{Wall: v, CPU: -1}, 2*time.Millisecond, v+3*time.Millisecond)
	}
	p := m.Snapshot().PostTiming
	if p.Count != 128 || p.Average != 66.5 || p.P95 != 124 || p.Last != 130 || p.CPU != -1 || p.Queue != 2 || p.Total != 133 || len(p.Recent) != 10 {
		t.Fatal(p)
	}
	for i, r := range p.Recent {
		if r.Wall != float64(130-i) || r.Queue != 2 || r.CPU != -1 || r.Total != r.Wall+3 {
			t.Fatal(i, r)
		}
	}
	w := httptest.NewRecorder()
	m.Metrics(w, nil)
	if !strings.Contains(w.Body.String(), "service_post_compute_p95_seconds 0.124\n") || strings.Contains(w.Body.String(), "service_post_compute_thread_cpu_last_seconds") {
		t.Fatal(w.Body.String())
	}
	m.RecordPost(ComputeTime{Wall: 200 * time.Microsecond, CPU: 150 * time.Microsecond}, 0, time.Millisecond)
	if next := m.Snapshot().PostTiming; next.Last != 0.2 || next.CPU != 0.15 || p.Recent[0].Wall != 130 {
		t.Fatal(next)
	}
}

func TestPostConcurrent(t *testing.T) {
	m := new(Meter)
	var wg sync.WaitGroup
	for i := 1; i <= 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				v := time.Duration(i) * time.Millisecond
				m.RecordPost(ComputeTime{Wall: v, CPU: v / 2}, v, v*2)
				p := m.Snapshot().PostTiming
				if p.Last != p.Queue || p.Last != p.CPU*2 || p.Total != p.Last*2 || p.Recent[0].Wall != p.Last {
					t.Error(fmt.Sprint(p))
					return
				}
			}
		}(i)
	}
	wg.Wait()
}

func TestSeparateChildWallTiming(t *testing.T) {
	m := NewMeter(Limits{Slots: 1}, 2)
	m.RecordPost(ComputeTime{Wall: 200 * time.Millisecond, ChildWall: 150 * time.Millisecond, CPU: 100 * time.Millisecond}, 0, 210*time.Millisecond)
	p := m.Snapshot().PostTiming
	if p == nil || len(p.Recent) != 1 || p.Recent[0].ChildWall != 150 || p.Recent[0].Wall != 200 || p.Recent[0].CPU != 100 {
		t.Fatal(p)
	}
}

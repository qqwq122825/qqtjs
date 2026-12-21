package monitor

import (
	"fmt"
	"io"
	"qqtjs/internal/profiling"
	"runtime"
	"slices"
	"sync"
	"time"
)

// ComputeTime travels with this call only. CPU is for the calling thread,
// not the whole process, and excludes work delegated to other threads.
type ComputeTime struct {
	Trace     *profiling.Trace
	Wall, CPU time.Duration
	ChildWall time.Duration // actual native-child execution wall; Wall may include RPC
}

func TimeCompute(run func()) ComputeTime {
	// Keep both thread-clock reads on the same thread, never around I/O or
	// slot waits. Unlock even if the backend panics.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	before := threadCPU()
	started := time.Now()
	run()
	wall := time.Since(started)
	after := threadCPU()
	d := ComputeTime{Wall: wall, ChildWall: wall, CPU: -1}
	if before >= 0 && after >= before {
		d.CPU = after - before
	}
	return d
}

const postWindow = 128

type postSample struct {
	ComputeTime
	queue, total time.Duration
	at           int64
}

type recentPosts struct {
	sync.Mutex
	data        [postWindow]postSample
	next, count int
}

// Keep only durations and completion time. No payload, response or client key.
func (m *Meter) RecordPost(c ComputeTime, queue, total time.Duration) {
	if c.Wall <= 0 {
		return
	}
	r := &m.posts
	r.Lock()
	r.data[r.next] = postSample{c, queue, total, time.Now().UnixMilli()}
	r.next = (r.next + 1) % postWindow
	r.count = min(r.count+1, postWindow)
	r.Unlock()
}

type PostRow struct {
	NativeAccounting string             `json:"native_accounting,omitempty"`
	Stages           map[string]float64 `json:"native_stages_ms,omitempty"`
	StageCPU         map[string]float64 `json:"native_stage_thread_cpu_ms,omitempty"`
	ChildWall        float64            `json:"child_wall_ms"`
	At               int64              `json:"at_ms"`
	Wall             float64            `json:"compute_ms"`
	CPU              float64            `json:"cpu_ms"`
	Queue            float64            `json:"queue_ms"`
	Total            float64            `json:"total_ms"`
}

type PostTiming struct {
	Recent  []PostRow `json:"recent"`
	Count   int       `json:"count"`
	LastAt  int64     `json:"last_at_ms"`
	Last    float64   `json:"last_ms"`
	CPU     float64   `json:"last_cpu_ms"`
	Queue   float64   `json:"last_queue_ms"`
	Total   float64   `json:"last_total_ms"`
	Average float64   `json:"avg_ms"`
	P95     float64   `json:"p95_ms"`
}

func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

// Exact nearest-rank percentile over the last 128 completions. Sorting is
// bounded and only happens off the request path when stats are read.
func (r *recentPosts) snapshot() *PostTiming {
	r.Lock()
	n := r.count
	if n == 0 {
		r.Unlock()
		return nil
	}
	var newest [10]postSample
	for i := 0; i < min(n, len(newest)); i++ {
		newest[i] = r.data[(r.next+postWindow-1-i)%postWindow]
	}
	var values [postWindow]time.Duration
	for i := 0; i < n; i++ {
		values[i] = r.data[i].Wall
	}
	r.Unlock()
	var sum time.Duration
	for _, v := range values[:n] {
		sum += v
	}
	slices.Sort(values[:n])
	rows := make([]PostRow, min(n, len(newest)))
	for i := range rows {
		p := newest[i]
		rows[i] = PostRow{Stages: p.Trace.Milliseconds(), StageCPU: p.Trace.CPUMilliseconds(), NativeAccounting: p.Trace.Accounting(), At: p.at, Wall: ms(p.Wall), ChildWall: ms(p.ChildWall), CPU: -1, Queue: ms(p.queue), Total: ms(p.total)}
		if p.CPU >= 0 {
			rows[i].CPU = ms(p.CPU)
		}
	}
	last := rows[0]
	return &PostTiming{
		Count: n, Recent: rows, LastAt: last.At, Last: last.Wall,
		CPU: last.CPU, Queue: last.Queue, Total: last.Total,
		Average: ms(sum) / float64(n), P95: ms(values[(95*n-1)/100]),
	}
}

func (p *PostTiming) writeMetrics(w io.Writer) {
	if p == nil {
		return
	}
	fmt.Fprintf(w, "service_post_compute_samples %d\nservice_post_compute_last_timestamp_seconds %.3f\n", p.Count, float64(p.LastAt)/1000)
	fmt.Fprintf(w, "service_post_compute_last_seconds %g\nservice_post_compute_avg_seconds %g\nservice_post_compute_p95_seconds %g\n", p.Last/1000, p.Average/1000, p.P95/1000)
	fmt.Fprintf(w, "service_post_queue_last_seconds %g\nservice_post_handler_last_seconds %g\n", p.Queue/1000, p.Total/1000)
	if p.CPU >= 0 {
		fmt.Fprintf(w, "service_post_compute_thread_cpu_last_seconds %g\n", p.CPU/1000)
	}
}

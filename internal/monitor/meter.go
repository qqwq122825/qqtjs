// Package monitor keeps per-request work to bounded atomic updates.
// Only the sampler touches the OS, calls the peer, or builds a JSON document.
package monitor

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

type Gate struct {
	n     atomic.Int64
	limit func() int
	wake  atomic.Pointer[chan struct{}]
}

func (g *Gate) Used() int64 { return g.n.Load() }

// The limit function is bound once. Resizing never replaces the in-use counter.
func (g *Gate) Take() bool {
	for {
		n := g.n.Load()
		if g.limit != nil {
			if limit := g.limit(); limit > 0 && n >= int64(limit) {
				return false
			}
		}
		if g.n.CompareAndSwap(n, n+1) {
			return true
		}
	}
}
func (g *Gate) Release() { g.n.Add(-1); g.Notify() }

// Changes lazily installs one coalescing wakeup per gate, not one timer per
// polling interval. Notifications are hints; Take remains the admission check.
func (g *Gate) Changes() <-chan struct{} {
	p := g.wake.Load()
	if p == nil {
		c := make(chan struct{}, 1)
		g.wake.CompareAndSwap(nil, &c)
		p = g.wake.Load()
	}
	return *p
}
func (g *Gate) Notify() {
	if p := g.wake.Load(); p != nil {
		select {
		case *p <- struct{}{}:
		default:
		}
	}
}

var upperUS = [...]int64{25, 50, 75, 100, 150, 200, 250, 300, 400, 500, 750, 1000, 1500, 2000, 3000, 4000, 5000, 7500, 10000, 15000, 20000, 30000, 40000, 50000, 75000, 100000, 150000, 200000, 300000, 500000, 750000, 1000000, 1500000, 2000000, 3000000, 5000000, 10000000, 30000000, 60000000}

// Limits is published as one immutable value, including the queue budget.
type Limits struct {
	ManualCapacity  bool // panel values bypass automatic resource-budget admission
	Slots, Sessions int
	WSVMs           int
	VM              VMBudget
	QueueWait       time.Duration
}

func NewMeter(l Limits, connections int) *Meter {
	m := &Meter{}
	m.SetLimits(l)
	m.Slots.limit = func() int { return m.Limits().Slots }
	m.Sessions.limit = func() int { return m.Limits().Sessions }
	m.Connections.limit = func() int { return connections }
	// First-frame parsing is not native compute. Bind its small cap once; never unlimited.
	lightLimit := min(8, max(1, runtime.GOMAXPROCS(0)))
	m.WSLight.limit = func() int { return lightLimit }
	return m
}

func (m *Meter) SetLimits(l Limits) {
	m.vm.Lock()
	m.limits.Store(&l)
	m.vm.Unlock()
	m.Slots.Notify()
}
func (m *Meter) Limits() Limits {
	if l := m.limits.Load(); l != nil {
		return *l
	}
	return Limits{}
}

type Meter struct {
	EngineRSS    func() int64      // child RSS, sampled off hot path
	EngineStatus func() (int, int) // assigned before Start; native child counts only

	posts                                                                    recentPosts
	vm                                                                       vmState
	limits                                                                   atomic.Pointer[Limits]
	Denied                                                                   atomic.Int64
	Single                                                                   bool
	Local429, Peer429                                                        atomic.Int64
	Slots, Sessions, Connections                                             Gate
	WSLight                                                                  Gate
	WSLightRejected                                                          atomic.Int64
	total, ok, reject, other, failed, timeout, post, get, ws, elapsed, sumUS atomic.Int64
	hist                                                                     [len(upperUS)]atomic.Int64
	cache                                                                    atomic.Pointer[Snapshot]
	httpHist, cumulative                                                     [len(upperUS)]atomic.Int64
}

func (m *Meter) Record(status int, method string, d time.Duration) {
	ws := method == "WS"
	if ws {
		m.ws.Add(1)
	} else if method == "GET" {
		m.get.Add(1)
	} else {
		m.post.Add(1)
	}
	switch {
	case status == 429:
		m.reject.Add(1)
	case status >= 500:
		m.failed.Add(1)
	case status >= 400:
		m.other.Add(1)
	case status >= 200 && status < 300:
		m.ok.Add(1)
	}
	if status == 504 || status == 408 {
		m.timeout.Add(1)
	}
	us := d.Microseconds()
	m.elapsed.Add(us)
	m.sumUS.Add(us)
	for i, u := range upperUS {
		if us <= u || i == len(upperUS)-1 {
			m.hist[i].Add(1)
			m.cumulative[i].Add(1)
			if !ws {
				m.httpHist[i].Add(1)
			}
			break
		}
	}
	m.total.Add(1)
}

type Totals struct {
	Requests int64 `json:"requests"`
	Success  int64 `json:"success"`
	Rejected int64 `json:"rejected"`
	Failed   int64 `json:"failed"`
	Other4   int64 `json:"other_4xx"`
	Timeouts int64 `json:"timeouts"`
	Post     int64 `json:"post"`
	Get      int64 `json:"get"`
	WS       int64 `json:"ws"`
}

// Window is the change in monotone counters since the last sample.
// Refusals also cover WS upgrades, which are not completed messages.
type Window struct {
	Denied     int64 `json:"ip_denied"`
	Completed  int64 `json:"completed"`
	Successful int64 `json:"successful"`
	LocalBusy  int64 `json:"local_busy"`
	PeerBusy   int64 `json:"peer_busy"`
	Rejected   int64 `json:"rejected"`
	Other4     int64 `json:"other_4xx"`
	Failed     int64 `json:"failed"`
	Timeouts   int64 `json:"timeouts"`
}

func (n *Node) delta(prev *Node) Window {
	t, p := n.Totals, prev.Totals
	return Window{Denied: n.Denied - prev.Denied,
		Completed: t.Requests - p.Requests, Successful: t.Success - p.Success,
		LocalBusy: n.Local429 - prev.Local429, PeerBusy: n.Peer429 - prev.Peer429,
		Rejected: t.Rejected - p.Rejected, Other4: t.Other4 - p.Other4,
		Failed: t.Failed - p.Failed, Timeouts: t.Timeouts - p.Timeouts,
	}
}

type Sample struct {
	Window    Window  `json:"window"`
	HostCPU   float64 `json:"host_cpu_pct"`
	MemoryPct float64 `json:"host_memory_pct"`
	Pressure  int     `json:"pressure_pct"`
	At        int64   `json:"at"`
	QPS       float64 `json:"qps"`
	Good      float64 `json:"success_qps"`
	P50       float64 `json:"p50_ms"`
	P95       float64 `json:"p95_ms"`
	P99       float64 `json:"p99_ms"`
	Avg       float64 `json:"avg_ms"`
	R429      float64 `json:"rate_429"`
	R5        float64 `json:"rate_5xx"`
	InFlight  int64   `json:"inflight"`
	CPU       float64 `json:"cpu_pct"`
	RSS       int64   `json:"rss_bytes"`
}
type Node struct {
	VMStats
	WSLightInFlight int64   `json:"ws_light_inflight"`
	WSLightLimit    int     `json:"ws_light_limit"`
	WSLightRejects  int64   `json:"ws_light_rejected_total"`
	Denied          int64   `json:"ip_denied_total"`
	MaxConnections  int64   `json:"max_connections"`
	Cores           int     `json:"go_procs"`
	Local429        int64   `json:"local_429"`
	Peer429         int64   `json:"upstream_429"`
	HTTPQPS         float64 `json:"http_qps"`
	WSQPS           float64 `json:"ws_qps"`
	HTTPP50         float64 `json:"http_p50_ms"`
	HTTPP95         float64 `json:"http_p95_ms"`
	HTTPP99         float64 `json:"http_p99_ms"`
	Sample
	Totals           Totals  `json:"totals"`
	Max              int64   `json:"limit"`
	QueueWaitSeconds float64 `json:"queue_wait_seconds"`
	Sessions         int64   `json:"sessions"`
	MaxSessions      int64   `json:"max_sessions"`
	Connections      int64   `json:"connections"`
	FD               int     `json:"fd"`
	Goroutines       int     `json:"goroutines"`
	CPUSeconds       float64 `json:"cpu_seconds"`
}
type Snapshot struct {
	NativeRSS       int64 `json:"native_rss_bytes,omitempty"`
	EngineProcesses int   `json:"engine_processes,omitempty"`
	EngineReady     int   `json:"engine_ready,omitempty"`

	PostTiming  *PostTiming `json:"post_timing,omitempty"`
	MemoryTotal uint64      `json:"host_memory_total_bytes"`
	MemoryUsed  uint64      `json:"host_memory_used_bytes"`
	Single      bool        `json:"single"`
	Reason      string      `json:"pressure_reason"`
	ServiceCPU  float64     `json:"service_cpu_pct"`
	Node
	Worker  *Node    `json:"worker,omitempty"`
	History []Sample `json:"history,omitempty"`
}

func (m *Meter) fillLimits(n *Node) {
	l := m.Limits()
	n.VMStats = m.VMStats()
	n.VMStats.Max = l.WSVMs
	n.Max, n.MaxSessions = int64(l.Slots), int64(l.Sessions)
	n.QueueWaitSeconds = l.QueueWait.Seconds()
	n.WSLightInFlight, n.WSLightRejects = m.WSLight.Used(), m.WSLightRejected.Load()
	if m.WSLight.limit != nil {
		n.WSLightLimit = m.WSLight.limit()
	}
	if m.Connections.limit != nil {
		n.MaxConnections = int64(m.Connections.limit())
	}
}

// Return current limits even between samples. Never mutate the shared snapshot.
func (m *Meter) Snapshot() *Snapshot {
	var s Snapshot
	if m.EngineRSS != nil {
		s.NativeRSS = -1
	}
	if cached := m.cache.Load(); cached != nil {
		s = *cached
	}
	m.fillLimits(&s.Node)
	if m.EngineStatus != nil {
		s.EngineProcesses, s.EngineReady = m.EngineStatus()
	}
	s.PostTiming = m.posts.snapshot()
	return &s
}
func (m *Meter) Stats(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(m.Snapshot())
}
func (m *Meter) Metrics(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	s := m.Snapshot()
	fmt.Fprintf(w, "service_native_engine_processes %d\nservice_native_engine_ready %d\n", s.EngineProcesses, s.EngineReady)
	fmt.Fprintf(w, "service_native_engine_rss_bytes %d\n", s.NativeRSS)
	t := s.Totals
	s.VMStats.writeMetrics(w)
	s.PostTiming.writeMetrics(w)
	fmt.Fprintf(w, "service_queue_wait_seconds %g\n", s.QueueWaitSeconds)
	fmt.Fprintf(w, "service_ws_light_inflight %d\nservice_ws_light_limit %d\nservice_ws_light_rejected_total %d\n", s.WSLightInFlight, s.WSLightLimit, s.WSLightRejects)
	fmt.Fprintf(w, "service_ip_denied_total %d\n", s.Denied)
	fmt.Fprintf(w, "service_requests_total %d\nservice_success_total %d\nservice_post_total %d\nservice_ws_total %d\nservice_429_total %d\nservice_5xx_total %d\nservice_other_4xx_total %d\nservice_timeout_total %d\n", t.Requests, t.Success, t.Post, t.WS, t.Rejected, t.Failed, t.Other4, t.Timeouts)
	fmt.Fprintf(w, "service_inflight %d\nservice_limit %d\nservice_qps %g\nservice_p50_ms %g\nservice_p95_ms %g\nservice_p99_ms %g\nprocess_cpu_seconds_total %g\nprocess_resident_memory_bytes %d\nprocess_open_fds %d\ngo_goroutines %d\n", m.Slots.Used(), s.Max, s.QPS, s.P50, s.P95, s.P99, s.CPUSeconds, s.RSS, s.FD, s.Goroutines)
	fmt.Fprintf(w, "service_get_total %d\nservice_ws_sessions %d\nservice_ws_limit %d\nservice_http_qps %g\nservice_ws_qps %g\n", t.Get, m.Sessions.Used(), s.MaxSessions, s.HTTPQPS, s.WSQPS)
	fmt.Fprintf(w, "service_local_429_total %d\nservice_upstream_429_total %d\nservice_go_procs %d\n", m.Local429.Load(), m.Peer429.Load(), s.Cores)
	if s.Single || s.Worker != nil || len(s.History) > 0 {
		if s.HostCPU >= 0 {
			fmt.Fprintf(w, "host_cpu_usage_percent %g\n", s.HostCPU)
		}
		if s.MemoryPct >= 0 {
			fmt.Fprintf(w, "host_memory_usage_percent %g\nhost_memory_used_bytes %d\nhost_memory_total_bytes %d\n", s.MemoryPct, s.MemoryUsed, s.MemoryTotal)
		}
	}
	if s.Single || s.Worker != nil {
		fmt.Fprintf(w, "service_pressure_percent %d\n", s.Pressure)
	}
	fmt.Fprintln(w, "# TYPE service_duration_seconds histogram")
	var count int64
	for i, b := range upperUS {
		count += m.cumulative[i].Load()
		fmt.Fprintf(w, "service_duration_seconds_bucket{le=\"%g\"} %d\n", float64(b)/1e6, count)
	}
	fmt.Fprintf(w, "service_duration_seconds_bucket{le=\"+Inf\"} %d\nservice_duration_seconds_sum %g\nservice_duration_seconds_count %d\n", count, float64(m.sumUS.Load())/1e6, count)
	if s.Worker != nil {
		fmt.Fprintf(w, "worker_inflight %d\nworker_limit %d\nworker_average_ms %g\n", s.Worker.InFlight, s.Worker.Max, s.Worker.Avg)
	}
}
func processTime() float64 {
	var r syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &r) != nil {
		return -1
	}
	return float64(r.Utime.Nano()+r.Stime.Nano()) / 1e9
}
func resources() (int64, int) {
	fdPath := "/proc/self/fd"
	var rss int64 = -1
	if runtime.GOOS == "darwin" {
		fdPath = "/dev/fd"
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		b, err := exec.CommandContext(ctx, "/bin/ps", "-o", "rss=", "-p", strconv.Itoa(os.Getpid())).Output()
		if err == nil {
			if k, e := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64); e == nil {
				rss = k * 1024
			}
		}
	} else if b, err := os.ReadFile("/proc/self/statm"); err == nil {
		var all, res int64
		if n, _ := fmt.Sscan(string(b), &all, &res); n == 2 {
			rss = res * int64(os.Getpagesize())
		}
	}
	items, err := os.ReadDir(fdPath)
	if err != nil {
		return rss, -1
	}
	return rss, len(items) - 1
}
func (m *Meter) totals() Totals {
	return Totals{m.total.Load(), m.ok.Load(), m.reject.Load(), m.failed.Load(), m.other.Load(), m.timeout.Load(), m.post.Load(), m.get.Load(), m.ws.Load()}
}
func quantiles(hist *[len(upperUS)]atomic.Int64) (float64, float64, float64) {
	var bins [len(upperUS)]int64
	var n int64
	for i := range bins {
		bins[i] = hist[i].Swap(0)
		n += bins[i]
	}
	q := func(p int64) float64 {
		if n == 0 {
			return 0
		}
		var c int64
		for i, v := range bins {
			c += v
			if c*100 >= n*p {
				return float64(upperUS[i]) / 1000
			}
		}
		return 0
	}
	return q(50), q(95), q(99)
}

// Start publishes immutable snapshots; a slow or absent Worker never blocks admission.
func (m *Meter) Start(ctx context.Context, fetch func(context.Context) *Node) {
	last := time.Now()
	prev := &Snapshot{Node: Node{Cores: runtime.GOMAXPROCS(0), Local429: m.Local429.Load(), Peer429: m.Peer429.Load(), CPUSeconds: processTime(), FD: -1, Sample: Sample{At: last.Unix(), RSS: -1}}}
	m.fillLimits(&prev.Node)
	if m.EngineRSS != nil {
		prev.NativeRSS = -1
	}
	prev.Single = m.Single
	prev.HostCPU = -1
	prev.MemoryPct = -1
	prev.Pressure = -1
	prev.Reason = "unavailable"
	m.cache.Store(prev)
	go func() {
		hostClock := readCPU()
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			now := time.Now()
			dur := now.Sub(last).Seconds()
			last = now
			t := m.totals()
			n := t.Requests - prev.Totals.Requests
			s := &Snapshot{Node: Node{Cores: runtime.GOMAXPROCS(0), Local429: m.Local429.Load(), Peer429: m.Peer429.Load(), Totals: t, CPUSeconds: processTime(), Sessions: m.Sessions.Used(), Connections: m.Connections.Used(), Goroutines: runtime.NumGoroutine()}}
			s.Single = m.Single
			s.Denied = m.Denied.Load()
			s.Window = s.Node.delta(&prev.Node)
			m.fillLimits(&s.Node)
			s.At = now.Unix()
			s.InFlight = m.Slots.Used()
			s.CPU = (s.CPUSeconds - prev.CPUSeconds) * 100 / dur
			s.QPS = float64(n) / dur
			s.Good = float64(t.Success-prev.Totals.Success) / dur
			us := m.elapsed.Swap(0)
			if n > 0 {
				s.R429 = float64(t.Rejected-prev.Totals.Rejected) / float64(n)
				s.R5 = float64(t.Failed-prev.Totals.Failed) / float64(n)
				s.Avg = float64(us) / float64(n) / 1000
			}
			s.P50, s.P95, s.P99 = quantiles(&m.hist)
			s.HTTPP50, s.HTTPP95, s.HTTPP99 = quantiles(&m.httpHist)
			s.HTTPQPS = float64(t.Post+t.Get-prev.Totals.Post-prev.Totals.Get) / dur
			s.WSQPS = float64(t.WS-prev.Totals.WS) / dur
			s.RSS, s.FD = resources()
			if m.Single {
				costRSS := s.RSS
				if m.EngineRSS != nil {
					s.NativeRSS = m.EngineRSS()
					if s.NativeRSS < 0 || costRSS < 0 {
						costRSS = -1
					} else {
						costRSS += s.NativeRSS
					}
				}
				m.sampleCosts(costRSS)
			}
			if fetch != nil {
				s.Worker = fetch(ctx)
			}
			if m.Single || fetch != nil {
				hostClock = s.host(hostClock)
				s.measure()
				history := prev.History
				if len(history) >= 60 {
					history = history[1:]
				}
				s.History = append(append([]Sample(nil), history...), s.Sample)
			}
			m.cache.Store(s)
			prev = s
		}
	}()
}

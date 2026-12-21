// Package transport handles framing, limits and overload, never the test fields.
package transport

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"runtime/debug"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/gorilla/websocket"
	"qqtjs/internal/diagnostic"
	"qqtjs/internal/monitor"
	"qqtjs/internal/profiling"
)

type Config struct {
	WSVMs                                               int
	VM                                                  monitor.VMBudget
	WSVMIdle, WSStartTimeout                            time.Duration
	Listen                                              string
	Slots, Sessions, Connections, Body, Message, Memory int
	Timeout, Idle, Lifetime                             time.Duration
	QueueWait                                           time.Duration
}

func Flags(edge bool) *Config { return FlagsAt(edge, "") }
func FlagsAt(edge bool, listen string) *Config {
	var c Config
	sessions := 512
	slots := runtime.GOMAXPROCS(0)
	if slots < 1 {
		slots = 1
	}
	if slots > 128 {
		slots = 128
	}
	addr, name, mem, timeout := "127.0.0.1:8081", "slots", 1024, 5*time.Second
	if edge {
		addr, name, slots, mem, timeout = "127.0.0.1:8090", "max-inflight", 0, 768, 6*time.Second
		sessions = 0
	}
	if !edge {
		flag.IntVar(&c.WSVMs, "ws-vms", 1, "resident WebSocket VM cap (0 disables starts)")
		flag.IntVar(&c.VM.Total, "vm-budget-mib", 0, "native VM envelope after non-VM headroom, MiB")
		flag.IntVar(&c.VM.Post, "vm-post-mib", 0, "measured peak MiB per POST plus margin")
		flag.IntVar(&c.VM.WS, "vm-ws-mib", 0, "measured peak MiB per WS VM plus margin")
		flag.DurationVar(&c.WSVMIdle, "ws-vm-idle", 0, "shorter idle time while a WS owns a VM (0 inherits -idle)")
		flag.DurationVar(&c.WSStartTimeout, "ws-start-timeout", 0, "boot + start deadline (0 inherits -timeout)")
	}
	if listen != "" {
		addr = listen
	}
	flag.StringVar(&c.Listen, "listen", addr, "service address")
	flag.IntVar(&c.Slots, name, slots, "parallel calls (gateway: 0 = count only)")
	flag.IntVar(&c.Sessions, "sessions", sessions, "open WebSockets (gateway: 0 = count only)")
	flag.IntVar(&c.Connections, "connections", 4096, "accepted sockets")
	flag.IntVar(&c.Message, "message", 65536, "max WebSocket text bytes")
	flag.IntVar(&c.Body, "body", 16384, "max input bytes")
	flag.IntVar(&c.Memory, "memory", mem, "Go soft memory budget in MiB")
	flag.DurationVar(&c.Timeout, "timeout", timeout, "one call deadline")
	flag.DurationVar(&c.Idle, "idle", 30*time.Second, "keep-alive / WS idle")
	flag.DurationVar(&c.Lifetime, "lifetime", 5*time.Minute, "WS wall clock limit")
	flag.DurationVar(&c.QueueWait, "queue-wait", 3*time.Second, "bounded wait for a compute slot before 429 (0 = reject immediately)")
	return &c
}
func (c Config) Limits() monitor.Limits {
	return monitor.Limits{WSVMs: c.WSVMs, VM: c.VM, Slots: c.Slots, Sessions: c.Sessions, QueueWait: c.QueueWait}
}

func (c Config) Validate(edge bool) error {
	low, high := 1, 128
	if edge {
		low, high = 0, 2048
	}
	if c.Slots < low || c.Slots > high || c.Connections < 1 || c.Sessions < low || c.Sessions > c.SessionCeiling() || c.Connections < c.Sessions || c.Connections > 32768 ||
		c.Message < 65536 || c.Message > 262144 || c.Body < 1024 || c.Body > 256<<10 || c.Memory < 128 || c.Memory > 1400 ||
		c.Timeout < 10*time.Millisecond || c.Timeout > 10*time.Second || c.Idle < time.Second || c.Idle > 120*time.Second ||
		c.Lifetime < c.Idle || c.Lifetime > 15*time.Minute || c.QueueWait < 0 || c.QueueWait > 60*time.Second {
		return errors.New("server parameter out of bounds; see README.md")
	}
	if !edge {
		if c.WSVMIdle < 0 || c.WSVMIdle > c.Idle || c.WSVMIdle > 0 && c.WSVMIdle < time.Second ||
			c.WSStartTimeout < 0 || c.WSStartTimeout > 10*time.Second || c.WSStartTimeout > 0 && c.WSStartTimeout < c.Timeout {
			return errors.New("ws-vm-idle must be 0 or 1s..idle; ws-start-timeout must be 0 or timeout..10s")
		}
		if err := c.ValidateVM(); err != nil {
			return err
		}
	}
	// Without an application gate, TCP socket count bounds simultaneous inputs.
	calls, sessions := c.Slots, c.Sessions
	if calls == 0 {
		calls = c.Connections
	}
	if sessions == 0 {
		sessions = c.Connections
	}
	if calls*c.Body+sessions*c.Message > c.Memory<<19 {
		return errors.New("input reservations exceed 1/2 of memory budget")
	}
	return nil
}

func (c Config) SessionCeiling() int {
	if c.VM.Total == 0 {
		return 1024
	}
	return monitor.MaxWS
}

func (c Config) ValidateVM() error {
	ceiling := c.VM.Ceiling(c.Slots)
	if ceiling < 0 {
		return errors.New("VM 预算参数不完整，或不足以预留全部 POST 槽位")
	}
	if c.WSVMs < 0 || c.WSVMs > monitor.MaxWS {
		return errors.New("WS 驻留 VM 上限必须是 0–8192 的整数")
	}
	if c.VM.Total == 0 && c.WSVMs > 1 {
		return errors.New("未配置 VM 预算和单台成本，WS 驻留上限只能设为 0 或 1")
	}
	if c.WSVMs > ceiling {
		return fmt.Errorf("超出 VM 预算：预留 %d 个 POST 槽位后，WS 驻留上限最多为 %d", c.Slots, ceiling)
	}
	return nil
}

type Reply struct {
	Compute monitor.ComputeTime `json:"-"`
	Status  int
	Body    []byte
	End     bool
}

func Fail(code int, reason string) Reply {
	retry := 0
	if code == 429 {
		retry = 1
	}
	b, _ := json.Marshal(struct {
		Status int    `json:"status"`
		Error  string `json:"error"`
		Retry  int    `json:"retry_after,omitempty"`
	}{code, reason, retry})
	return Reply{Status: code, Body: b, End: code >= 500}
}
func send(w http.ResponseWriter, a Reply) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	if a.Status == 429 {
		w.Header().Set("Retry-After", "1")
	}
	w.WriteHeader(a.Status)
	_, _ = w.Write(a.Body)
}

type Session interface {
	Serve(*Server, *websocket.Conn)
	Close()
}
type Backend interface {
	HTTP(context.Context, string, []byte) Reply
	Open(context.Context) (Session, int)
}
type Server struct {
	Debug  *diagnostic.Recorder
	Permit func(*http.Request) bool
	Config
	Backend       Backend
	Meter         *monitor.Meter
	drain         context.Context
	closeSessions context.CancelFunc
	stopping      atomic.Bool
}

func New(c Config, b Backend) *Server {
	m := monitor.NewMeter(c.Limits(), c.Connections)
	drain, cancel := context.WithCancel(context.Background())
	return &Server{Config: c, Backend: b, Meter: m, drain: drain, closeSessions: cancel}
}
func (s *Server) Mux(guard ...func(http.HandlerFunc) http.HandlerFunc) *http.ServeMux {
	m := http.NewServeMux()
	m.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { fmt.Fprintln(w, "ok") })
	business := func(next http.HandlerFunc) http.HandlerFunc {
		if s.Permit == nil {
			return next
		}
		return func(w http.ResponseWriter, r *http.Request) {
			if !s.Permit(r) {
				s.Meter.Denied.Add(1)
				w.Header().Set("Cache-Control", "no-store")
				send(w, Fail(http.StatusForbidden, "ip_denied"))
				return
			}
			next(w, r)
		}
	}
	m.HandleFunc("POST /v3/get_headers", business(s.httpCall))
	m.HandleFunc("GET /v3/client_info", business(s.httpCall))
	m.HandleFunc("GET /v3/provisioning_session", business(s.ws))
	stats, metrics := s.Meter.Stats, s.Meter.Metrics
	if len(guard) != 0 {
		stats = guard[0](stats)
		metrics = guard[0](metrics)
	}
	m.HandleFunc("GET /metrics", metrics)
	m.HandleFunc("GET /api/stats", stats)
	return m
}

// A queued call keeps its original deadline, but retries against the live
// slot ceiling. Lowering the ceiling does not interrupt running calls.
func (s *Server) waitSlot(ctx context.Context, deadline time.Time) bool {
	return s.waitGate(ctx, deadline, &s.Meter.Slots)
}
func (s *Server) waitGate(ctx context.Context, deadline time.Time, gate *monitor.Gate) bool {
	// Publish the wakeup channel BEFORE retrying Take, avoiding a lost release
	// between the caller's initial failed Take and joining the wait set.
	changed := gate.Changes()
	// A single notification is coalesced; passing the baton wakes additional
	// waiters after resize, cancellation or drain without waking the whole herd.
	defer gate.Notify()
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	for {
		if ctx.Err() != nil || s.Stopping() || !time.Now().Before(deadline) {
			return false
		}
		if gate.Take() {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-timer.C:
			return false
		case <-changed:
		}
	}
}

func (s *Server) httpCall(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	status := 500
	var queued, readTime, backendTime time.Duration
	var body, replyBody []byte
	var timing monitor.ComputeTime
	profiled := r.Method == http.MethodPost && s.Debug.RequestTrace()
	defer func() {
		total := time.Since(start)
		s.Meter.Record(status, r.Method, total)
		if s.Debug != nil && r.Method == http.MethodPost {
			ms := func(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }
			cpu := -1.0
			if timing.Wall > 0 && timing.CPU >= 0 {
				cpu = ms(timing.CPU)
			}
			s.Debug.Record(diagnostic.Row{Protocol: "POST", Profiled: profiled, NativeStages: timing.Trace.Milliseconds(), NativeStageCPU: timing.Trace.CPUMilliseconds(), NativeAccounting: timing.Trace.Accounting(), At: start.UnixMilli(), Status: status, Bytes: len(body), Queue: ms(queued), Read: ms(readTime), Backend: ms(backendTime), Wall: ms(timing.Wall), ChildWall: ms(timing.ChildWall), Dispatch: ms(max(0, timing.Wall-timing.ChildWall)), CPU: cpu, Total: ms(total), Slots: s.Meter.Slots.Used(), Sessions: s.Meter.Sessions.Used()}, body, replyBody)
		}
	}()
	respond := func(a Reply) { status = a.Status; replyBody = a.Body; timing = a.Compute; send(w, a) }
	if r.ContentLength > int64(s.Body) {
		respond(Fail(413, "too_large"))
		return
	}
	if s.Stopping() {
		respond(Fail(503, "draining"))
		return
	}
	rc := http.NewResponseController(w)
	if !s.Meter.Slots.Take() {
		waitStart := time.Now()
		wait := s.Meter.Limits().QueueWait
		if wait > 0 {
			// Only queued requests need an extension to the HTTP server timeouts.
			_ = rc.SetReadDeadline(start.Add(wait + s.Timeout))
			_ = rc.SetWriteDeadline(start.Add(wait + 2*s.Timeout + time.Second))
		}
		if wait == 0 || !s.waitSlot(r.Context(), start.Add(wait)) {
			queued = time.Since(waitStart)
			s.Meter.Local429.Add(1)
			s.Meter.SlotRejected()
			respond(Fail(429, "busy"))
			return
		}
		queued = time.Since(waitStart)
		_ = rc.SetWriteDeadline(time.Now().Add(2*s.Timeout + time.Second))
	}
	defer s.Meter.Slots.Release()
	deadline := time.Now().Add(s.Timeout)
	_ = rc.SetReadDeadline(deadline)
	readStart := time.Now()
	var err error
	body, err = io.ReadAll(http.MaxBytesReader(w, r.Body, int64(s.Body)))
	readTime = time.Since(readStart)
	if err != nil {
		var tooBig *http.MaxBytesError
		var ne net.Error
		switch {
		case errors.As(err, &tooBig):
			respond(Fail(413, "too_large"))
		case errors.As(err, &ne) && ne.Timeout():
			respond(Fail(408, "read_timeout"))
		default:
			respond(Fail(400, "read_failed"))
		}
		return
	}
	ctx, cancel := context.WithDeadline(r.Context(), deadline)
	if profiled {
		ctx = profiling.WithTrace(ctx)
	}
	defer cancel()
	var a Reply
	backendStart := time.Now()
	if r.Method == http.MethodPost && (s.Meter.Single || s.VM.Total > 0) {
		if !s.Meter.BeginPost() {
			s.Meter.Local429.Add(1)
			respond(Fail(429, "vm_budget"))
			return
		}
		func() {
			defer s.Meter.EndPost()
			a = s.Backend.HTTP(ctx, r.Method, body)
		}()
	} else {
		a = s.Backend.HTTP(ctx, r.Method, body)
	}
	backendTime = time.Since(backendStart)
	timing = a.Compute
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		a = Fail(504, "timeout")
		a.Compute = timing
	}
	if a.Status == 429 {
		s.Meter.Peer429.Add(1)
	}
	respond(a)
	if r.Method == http.MethodPost && a.Status == http.StatusOK && a.Compute.Wall > 0 {
		s.Meter.RecordPost(a.Compute, queued, time.Since(start))
	}
}
func (s *Server) ws(w http.ResponseWriter, r *http.Request) {
	if !websocket.IsWebSocketUpgrade(r) {
		send(w, Fail(400, "upgrade_required"))
		return
	}
	if s.Stopping() {
		send(w, Fail(503, "draining"))
		return
	}
	if !s.Meter.Sessions.Take() {
		s.Meter.SessionRejected()
		s.Meter.Local429.Add(1)
		send(w, Fail(429, "sessions_full"))
		return
	}
	defer s.Meter.Sessions.Release()
	ctx, cancel := context.WithTimeout(r.Context(), s.Timeout)
	peer, status := s.Backend.Open(ctx)
	cancel()
	if status == 429 {
		s.Meter.Peer429.Add(1)
	}
	if status != 0 {
		send(w, Fail(status, "upgrade_failed"))
		return
	}
	defer peer.Close()
	up := websocket.Upgrader{HandshakeTimeout: s.Timeout, ReadBufferSize: 2048, WriteBufferSize: 2048}
	c, err := up.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer c.Close()
	c.SetReadLimit(int64(s.Message))
	stopDrain := context.AfterFunc(s.drain, func() { CloseWS(c, 1001, "draining"); _ = c.Close() })
	defer stopDrain()
	peer.Serve(s, c)
}
func (s *Server) Stopping() bool { return s.stopping.Load() }
func CloseWS(c *websocket.Conn, code int, reason string) {
	_ = c.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, reason), time.Now().Add(200*time.Millisecond))
}
func CloseFor(c *websocket.Conn, status int) {
	switch status {
	case 429:
		CloseWS(c, 1013, "retry_after=1")
	case 504:
		CloseWS(c, 4004, "timeout")
	case 400:
		CloseWS(c, 1008, "invalid message")
	default:
		CloseWS(c, 1011, "worker error")
	}
}
func CloseStatus(code int) int {
	switch code {
	case 1013:
		return 429
	case 4004:
		return 504
	case 1009:
		return 413
	case 1008, 1003:
		return 400
	default:
		return 502
	}
}

// Dialogue serializes local exchanges. It is not used by the gateway.
type Dialogue struct {
	// Backend assertion about its initial server-owned state, never a client hint.
	// Serve consumes this once; all subsequent frames require normal compute slots.
	LightweightFirst bool
	// Optional one-step overrides set by the backend, not inferred from wire data.
	StepTimeout time.Duration
	PendingVM   bool
	Hello       []byte
	Next        func(context.Context, []byte) Reply
}

func (d *Dialogue) Close() { d.Next = nil; d.Hello = nil }
func (d *Dialogue) Serve(s *Server, c *websocket.Conn) {
	end := time.Now().Add(s.Lifetime)
	lightFirst := d.LightweightFirst
	write := func(b []byte) error {
		_ = c.SetWriteDeadline(earlier(time.Now().Add(s.Timeout), end))
		return c.WriteMessage(websocket.TextMessage, b)
	}
	if write(d.Hello) != nil {
		return
	}
	for {
		idle := s.Idle
		if d.PendingVM && s.WSVMIdle > 0 {
			idle = min(idle, s.WSVMIdle)
		}
		_ = c.SetReadDeadline(earlier(time.Now().Add(idle), end))
		typ, raw, err := c.ReadMessage()
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				if d.PendingVM {
					s.Meter.IdleExpired()
				}
				CloseWS(c, 1008, "session expired")
			}
			return
		}
		start := time.Now()
		profiled := s.Debug.RequestTrace()
		var queue time.Duration
		if typ != websocket.TextMessage {
			CloseWS(c, 1003, "text only")
			s.Meter.Record(400, "WS", time.Since(start))
			return
		}
		if s.Stopping() {
			CloseWS(c, 1001, "draining")
			return
		}
		gate := &s.Meter.Slots
		light := lightFirst
		lightFirst = false // Cannot be renewed by any incoming payload or later state.
		if light {
			gate = &s.Meter.WSLight
		}
		if !gate.Take() {
			waitStart := time.Now()
			wait := s.Meter.Limits().QueueWait
			if wait == 0 || !s.waitGate(s.drain, earlier(start.Add(wait), end), gate) {
				s.Meter.Local429.Add(1)
				if light {
					s.Meter.WSLightRejected.Add(1)
				} else {
					s.Meter.SlotRejected()
				}
				CloseFor(c, 429)
				s.Meter.Record(429, "WS", time.Since(start))
				if s.Debug != nil {
					s.Debug.Record(diagnostic.Row{Protocol: "WS", Profiled: profiled, At: start.UnixMilli(), Status: 429, Bytes: len(raw), Queue: float64(time.Since(waitStart)) / float64(time.Millisecond), Total: float64(time.Since(start)) / float64(time.Millisecond), CPU: -1}, nil, nil)
				}
				return
			}
			queue = time.Since(waitStart)
		}
		timeout := s.Timeout
		if d.StepTimeout > 0 {
			timeout = d.StepTimeout
		}
		ctx, cancel := context.WithDeadline(context.Background(), earlier(time.Now().Add(timeout), end))
		if profiled {
			ctx = profiling.WithTrace(ctx)
		}
		backendStart := time.Now()
		a := d.Next(ctx, raw)
		backendTime := time.Since(backendStart)
		timing := a.Compute
		if ctx.Err() != nil && a.Status != 429 {
			a = Fail(504, "timeout")
		}
		cancel()
		writeStart := time.Now()
		if a.Status == 200 {
			err = write(a.Body)
		} else {
			CloseFor(c, a.Status)
		}
		if s.Debug != nil {
			ms := func(t time.Duration) float64 { return float64(t) / float64(time.Millisecond) }
			cpu := -1.0
			if timing.Wall > 0 && timing.CPU >= 0 {
				cpu = ms(timing.CPU)
			}
			s.Debug.Record(diagnostic.Row{Protocol: "WS", Profiled: profiled, NativeStages: timing.Trace.Milliseconds(), NativeStageCPU: timing.Trace.CPUMilliseconds(), NativeAccounting: timing.Trace.Accounting(), At: start.UnixMilli(), Status: a.Status, Bytes: len(raw), Queue: ms(queue), Backend: ms(backendTime), Wall: ms(timing.Wall), ChildWall: ms(timing.ChildWall), Dispatch: ms(max(0, timing.Wall-timing.ChildWall)), CPU: cpu, Write: ms(time.Since(writeStart)), Total: ms(time.Since(start)), Slots: s.Meter.Slots.Used(), Sessions: s.Meter.Sessions.Used()}, nil, a.Body)
		}
		s.Meter.Record(a.Status, "WS", time.Since(start))
		gate.Release()
		if err != nil || a.Status != 200 {
			return
		}
		if a.End {
			CloseWS(c, 1000, "")
			return
		}
	}
}
func earlier(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// Track hijacked connections as well as HTTP keep-alive sockets.
type limited struct {
	net.Listener
	gate *monitor.Gate
}
type conn struct {
	net.Conn
	gate   *monitor.Gate
	closed atomic.Bool
}

func (c *conn) Close() error {
	if c.closed.CompareAndSwap(false, true) {
		defer c.gate.Release()
		return c.Conn.Close()
	}
	return nil
}
func (l limited) Accept() (net.Conn, error) {
	for {
		c, e := l.Listener.Accept()
		if e != nil {
			return nil, e
		}
		if l.gate.Take() {
			return &conn{Conn: c, gate: l.gate}, nil
		}
		_ = c.Close()
	}
}
func (s *Server) Run(mux http.Handler, fetch func(context.Context) *monitor.Node) {
	if err := s.Validate(fetch != nil); err != nil {
		log.Fatal(err)
	}
	debug.SetMemoryLimit(int64(s.Memory) << 20)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ln, e := net.Listen("tcp", s.Listen)
	if e != nil {
		log.Fatal(e)
	}
	s.Meter.Start(ctx, fetch)
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 2 * time.Second, ReadTimeout: 2*time.Second + s.Timeout, WriteTimeout: 2*s.Timeout + time.Second, IdleTimeout: s.Idle, MaxHeaderBytes: 8 << 10}
	done := make(chan struct{})
	go func() {
		<-ctx.Done()
		s.stopping.Store(true)
		s.Meter.Slots.Notify()
		s.Meter.WSLight.Notify()
		limit, cancel := context.WithTimeout(context.Background(), s.Timeout+time.Second)
		defer cancel()
		_ = srv.Shutdown(limit)
		for (s.Meter.Slots.Used() > 0 || s.Meter.WSLight.Used() > 0) && limit.Err() == nil {
			time.Sleep(10 * time.Millisecond)
		}
		s.closeSessions()
		for s.Meter.Sessions.Used() > 0 && limit.Err() == nil {
			time.Sleep(10 * time.Millisecond)
		}
		close(done)
	}()
	l := s.Meter.Limits()
	log.Printf("listening on %s slots=%d sessions=%d queue-wait=%s ws-vms=%d vm-budget-mib=%d", ln.Addr(), l.Slots, l.Sessions, l.QueueWait, l.WSVMs, l.VM.Total)
	if e = srv.Serve(limited{ln, &s.Meter.Connections}); e != nil && e != http.ErrServerClosed {
		log.Fatal(e)
	}
	<-done
}

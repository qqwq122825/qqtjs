package nativepool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/shirou/gopsutil/v3/process"
	"io"
	"net"
	"net/rpc"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

type Config struct {
	Binary, CoreADI, StateDir string
	Processes, CPUs           int
	Timeout                   time.Duration
	command                   func(string, ...string) *exec.Cmd
}
type generation struct {
	client      *rpc.Client
	nextSession atomic.Uint64
	cmd         *exec.Cmd
	socket      string
	done        chan struct{}
	ready       atomic.Bool
	busy, live  atomic.Int64
	kill        sync.Once
}

func (g *generation) abort() {
	g.kill.Do(func() {
		select {
		case <-g.done:
			return
		default:
		}
		_ = g.cmd.Process.Kill()
	})
	<-g.done
	if g.client != nil {
		_ = g.client.Close()
	}
}

type slot struct {
	mu sync.RWMutex
	g  *generation
}

func (s *slot) get() *generation  { s.mu.RLock(); defer s.mu.RUnlock(); return s.g }
func (s *slot) set(g *generation) { s.mu.Lock(); s.g = g; s.mu.Unlock() }

type Pool struct {
	cfg       Config
	dir       string
	socketDir string
	slots     []*slot
	ctx       context.Context
	cancel    context.CancelFunc
	closed    atomic.Bool
	once      sync.Once
	watch     sync.WaitGroup
	pick      sync.Mutex
	next      uint64
	sequence  atomic.Uint64
}

func Start(ctx context.Context, c Config) (p *Pool, err error) {
	if c.Processes < 2 || c.Processes > 64 || c.CPUs < c.Processes || c.Timeout < time.Second {
		return nil, errors.New("invalid resident engine process configuration")
	}
	if !filepath.IsAbs(c.Binary) || !filepath.IsAbs(c.StateDir) {
		return nil, errors.New("absolute binary/state paths required")
	}
	if st, e := os.Stat(c.Binary); e != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0111 == 0 {
		return nil, errors.New("native executable unavailable")
	}
	if err = os.MkdirAll(c.StateDir, 0700); err != nil {
		return nil, err
	}
	root, e := filepath.EvalSymlinks(c.StateDir)
	if e != nil {
		return nil, e
	}
	dir, e := os.MkdirTemp(root, ".engine-pool-")
	if e != nil {
		return nil, e
	}
	run, cancel := context.WithCancel(ctx)
	p = &Pool{cfg: c, dir: dir, ctx: run, cancel: cancel}
	defer func(pool *Pool) {
		if err != nil {
			pool.Close()
		}
	}(p)
	socketRoot, socketErr := filepath.EvalSymlinks("/tmp")
	if socketErr != nil {
		return nil, socketErr
	}
	p.socketDir, err = os.MkdirTemp(socketRoot, ".qqtjs-rpc-")
	if err != nil {
		return nil, err
	}
	for i := 0; i < c.Processes; i++ {
		s := &slot{}
		p.slots = append(p.slots, s)
		g, e := p.spawn(i)
		if e != nil {
			return nil, e
		}
		s.set(g)
	}
	for i, s := range p.slots {
		p.watch.Add(1)
		go p.supervise(i, s)
	}
	return p, nil
}
func (p *Pool) spawn(index int) (*generation, error) {
	id := p.sequence.Add(1)
	socket := filepath.Join(p.socketDir, fmt.Sprintf("e%d-%d.sock", index, id))
	logPath := filepath.Join(p.dir, fmt.Sprintf("engine-%d-%d.log", index, id))
	f, e := os.OpenFile(logPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return nil, e
	}
	cpus := p.cfg.CPUs / p.cfg.Processes
	if index < p.cfg.CPUs%p.cfg.Processes {
		cpus++
	}
	factory := p.cfg.command
	if factory == nil {
		factory = exec.Command
	}
	args := []string{"-engine-worker-socket", socket, "-engine-parent-pid", fmt.Sprint(os.Getpid())}
	if p.cfg.CoreADI != "" {
		args = append(args, "-adi-binary", p.cfg.CoreADI)
	}
	cmd := factory(p.cfg.Binary, args...)
	cmd.Dir = p.dir
	cmd.Env = []string{"PATH=/usr/bin:/bin", "GOMAXPROCS=" + fmt.Sprint(cpus)}
	cmd.Stdout = f
	cmd.Stderr = f
	if e = cmd.Start(); e != nil {
		f.Close()
		return nil, e
	}
	g := &generation{cmd: cmd, socket: socket, done: make(chan struct{})}
	go func() { _ = cmd.Wait(); g.ready.Store(false); f.Close(); close(g.done) }()
	deadline := time.Now().Add(p.cfg.Timeout)
	for time.Now().Before(deadline) {
		select {
		case <-p.ctx.Done():
			g.abort()
			return nil, p.ctx.Err()
		case <-g.done:
			return nil, errors.New("native worker exited during startup")
		default:
		}
		conn, e := net.DialTimeout("unix", socket, 100*time.Millisecond)
		if e == nil {
			g.client = rpc.NewClientWithCodec(&clientCodec{c: conn})
			r, callErr := p.call(g, g.client, request{Op: opInfo})
			var profile struct {
				ClientInfo string `json:"client_info"`
				UserAgent  string `json:"user_agent"`
			}
			if callErr == nil && json.Unmarshal(r.Data, &profile) == nil && profile.ClientInfo != "" && profile.UserAgent != "" {
				g.ready.Store(true)
				return g, nil
			}
			g.abort()
			return nil, errors.New("native worker profile validation failed")
		}
		time.Sleep(20 * time.Millisecond)
	}
	g.abort()
	return nil, errors.New("native worker readiness timeout")
}
func (p *Pool) supervise(index int, s *slot) {
	defer p.watch.Done()
	g := s.get()
	delay := 250 * time.Millisecond
	for {
		select {
		case <-p.ctx.Done():
			return
		case <-g.done:
		}
		g.ready.Store(false)
		for {
			select {
			case <-p.ctx.Done():
				return
			case <-time.After(delay):
			}
			next, e := p.spawn(index)
			if e != nil {
				delay = min(30*time.Second, delay*2)
			}
			if e == nil {
				s.set(next)
				g = next
				delay = 250 * time.Millisecond
				break
			}
		}
	}
}
func (p *Pool) choose(session bool) (*generation, error) {
	p.pick.Lock()
	defer p.pick.Unlock()
	if p.closed.Load() || p.ctx.Err() != nil {
		return nil, errors.New("engine pool closed")
	}
	var best *generation
	bestScore := int64(1 << 62)
	n := len(p.slots)
	start := int(p.next % uint64(n))
	p.next++
	for i := 0; i < n; i++ {
		g := p.slots[(start+i)%n].get()
		if g == nil || !g.ready.Load() {
			continue
		}
		select {
		case <-g.done:
			continue
		default:
		}
		score := g.busy.Load()
		if session {
			score = g.live.Load()
		}
		if score < bestScore {
			best = g
			bestScore = score
		}
	}
	if best == nil {
		return nil, errors.New("no resident engine ready")
	}
	best.busy.Add(1)
	return best, nil
}
func (p *Pool) dial(g *generation) (*rpc.Client, error) {
	if g.client == nil {
		return nil, errors.New("native RPC unavailable")
	}
	return g.client, nil
}

func (p *Pool) call(g *generation, c *rpc.Client, q request) (response, error) {
	r, e := exchange(c, q, p.cfg.Timeout)
	if e != nil {
		// Operation errors have an acknowledged response and no untracked work.
		// Transport/protocol failure is ambiguous: kill/reap that generation before
		// returning, so the coordinator never releases a VM lease while C still runs.
		var acknowledged operationError
		if !errors.As(e, &acknowledged) {
			g.ready.Store(false)
			g.abort()
		}
	}
	return r, e
}
func (p *Pool) Info() ([]byte, error) {
	g, e := p.choose(false)
	if e != nil {
		return nil, e
	}
	defer g.busy.Add(-1)
	c, e := p.dial(g)
	if e != nil {
		return nil, e
	}
	r, e := p.call(g, c, request{Op: opInfo})
	return r.Data, e
}
func (p *Pool) Headers(b []byte) ([]byte, Timing, error)         { return p.headers(b, false) }
func (p *Pool) HeadersProfiled(b []byte) ([]byte, Timing, error) { return p.headers(b, true) }
func (p *Pool) headers(b []byte, profile bool) ([]byte, Timing, error) {
	if len(b) > maxRequest {
		return nil, Timing{}, errors.New("request too large")
	}
	g, e := p.choose(false)
	if e != nil {
		return nil, Timing{}, e
	}
	defer g.busy.Add(-1)
	c, e := p.dial(g)
	if e != nil {
		return nil, Timing{}, e
	}
	r, e := p.call(g, c, request{Op: opHeaders, Data: b, Profile: profile})
	return r.Data, r.Timing, e
}
func (p *Pool) Open() (Session, error) {
	g, e := p.choose(true)
	if e != nil {
		return nil, e
	}
	defer g.busy.Add(-1)
	c, e := p.dial(g)
	if e != nil {
		return nil, e
	}
	id := g.nextSession.Add(1)
	r, e := p.call(g, c, request{Op: opOpen, Session: id})
	if e != nil {
		return nil, e
	}
	if len(r.Data) == 0 {
		g.abort()
		return nil, errors.New("missing session greeting")
	}
	g.live.Add(1)
	return &remoteSession{pool: p, g: g, conn: c, id: id, hello: r.Data}, nil
}

type remoteSession struct {
	pool             *Pool
	g                *generation
	conn             *rpc.Client
	id               uint64
	hello            []byte
	mu               sync.Mutex
	terminal, closed bool
}

func (s *remoteSession) Initial() []byte                              { return append([]byte(nil), s.hello...) }
func (s *remoteSession) Step(b []byte) ([]byte, bool)                 { b, c, _ := s.step(b, false); return b, c }
func (s *remoteSession) StepProfiled(b []byte) ([]byte, bool, Timing) { return s.step(b, true) }
func (s *remoteSession) step(b []byte, profile bool) ([]byte, bool, Timing) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.terminal {
		return nil, true, Timing{CPUNS: -1}
	}
	s.g.busy.Add(1)
	defer s.g.busy.Add(-1)
	r, e := s.pool.call(s.g, s.conn, request{Op: opStep, Session: s.id, Data: b, Profile: profile})
	if e != nil {
		s.terminal = true
		return nil, true, Timing{CPUNS: -1}
	}
	s.terminal = r.Closed
	return r.Data, r.Closed, r.Timing
}
func (s *remoteSession) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.closed = true
	defer s.g.live.Add(-1)

	if s.terminal {
		return
	}
	_, _ = s.pool.call(s.g, s.conn, request{Op: opClose, Session: s.id})
	s.terminal = true
}
func (p *Pool) Status() (int, int) {
	ready := 0
	for _, s := range p.slots {
		g := s.get()
		if g != nil && g.ready.Load() {
			ready++
		}
	}
	return len(p.slots), ready
}
func (p *Pool) PIDs() []int {
	ids := []int{}
	for _, s := range p.slots {
		g := s.get()
		if g != nil && g.ready.Load() {
			ids = append(ids, g.cmd.Process.Pid)
		}
	}
	return ids
}
func (p *Pool) Close() error {
	p.once.Do(func() {
		p.closed.Store(true)
		p.cancel()
		p.watch.Wait()
		gens := []*generation{}
		for _, s := range p.slots {
			if g := s.get(); g != nil {
				g.ready.Store(false)
				gens = append(gens, g)
				_ = g.cmd.Process.Signal(syscall.SIGTERM)
			}
		}
		deadline := time.Now().Add(8 * time.Second)
		for _, g := range gens {
			remaining := time.Until(deadline)
			if remaining < 0 {
				remaining = 0
			}
			select {
			case <-g.done:
			case <-time.After(remaining):
				g.abort()
			}
		}
		_ = os.RemoveAll(p.dir)
		if p.socketDir != "" {
			_ = os.RemoveAll(p.socketDir)
		}
	})
	return nil
}

var _ io.Closer = (*Pool)(nil)

// RSS is sampled off the request path. A partial/restarting pool is unknown,
// never silently treated as zero for automatic memory budgeting.
func (p *Pool) RSS() int64 {
	var sum int64
	for _, s := range p.slots {
		g := s.get()
		if g == nil || !g.ready.Load() {
			return -1
		}
		proc, e := process.NewProcess(int32(g.cmd.Process.Pid))
		if e != nil {
			return -1
		}
		m, e := proc.MemoryInfo()
		if e != nil || !g.ready.Load() {
			return -1
		}
		sum += int64(m.RSS)
	}
	return sum
}

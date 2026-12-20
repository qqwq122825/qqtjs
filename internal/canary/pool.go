// Package canary runs isolated native workers behind a loopback-only test entry.
// It never changes the production listener, configuration, or executable.
package canary

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

type Config struct {
	Binary, CoreADI, Listen, StateDir                string
	Workers, Slots, Sessions, VMs, CPUs, GoMemoryMiB int
	Wait                                             time.Duration
	command                                          func(string, ...string) *exec.Cmd
}
type Share struct{ Index, Slots, Sessions, VMs, CPUs, GoMemoryMiB int }

func split(n, count, i int) int {
	v := n / count
	if i < n%count {
		v++
	}
	return v
}
func (c Config) Plan() ([]Share, error) {
	host, port, err := net.SplitHostPort(c.Listen)
	portNum, portErr := strconv.Atoi(port)
	if err != nil || portErr != nil || portNum < 0 || portNum > 65535 || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() {
		return nil, errors.New("canary listener must be a literal loopback IP:port")
	}
	if c.Workers < 1 || c.Workers > 64 || c.Slots < c.Workers || c.Sessions < c.Workers || c.VMs < 0 || c.CPUs < c.Workers || c.GoMemoryMiB/c.Workers < 128 || c.Wait < 0 {
		return nil, errors.New("invalid experiment totals: each worker needs >=1 slot/session/CPU and >=128 MiB Go budget")
	}
	result := make([]Share, c.Workers)
	for i := range result {
		result[i] = Share{i + 1, split(c.Slots, c.Workers, i), split(c.Sessions, c.Workers, i), split(c.VMs, c.Workers, i), split(c.CPUs, c.Workers, i), split(c.GoMemoryMiB, c.Workers, i)}
	}
	return result, nil
}

type child struct {
	cmd   *exec.Cmd
	url   *url.URL
	exit  chan struct{}
	log   *os.File
	ready atomic.Bool
}
type Pool struct {
	children  []*child
	client    *http.Client
	transport *http.Transport
	handler   http.Handler
	next      atomic.Uint64
	closed    atomic.Bool
	closeOnce sync.Once
	dir       string
	ctx       context.Context
	cancel    context.CancelFunc
}

func (p *Pool) Dir() string { return p.dir }
func (p *Pool) PIDs() []int {
	ids := []int{}
	for _, c := range p.children {
		ids = append(ids, c.cmd.Process.Pid)
	}
	return ids
}
func freeAddress() (string, error) {
	l, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		return "", e
	}
	addr := l.Addr().String()
	e = l.Close()
	return addr, e
}
func profile(ctx context.Context, client *http.Client, origin string) error {
	r, e := http.NewRequestWithContext(ctx, "GET", origin+"/v3/client_info", nil)
	if e != nil {
		return e
	}
	res, e := client.Do(r)
	if e != nil {
		return e
	}
	defer res.Body.Close()
	var v struct {
		ClientInfo string `json:"client_info"`
		UserAgent  string `json:"user_agent"`
	}
	if res.StatusCode != 200 {
		return fmt.Errorf("client_info HTTP %d", res.StatusCode)
	}
	if e = json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&v); e != nil {
		return e
	}
	if strings.TrimSpace(v.ClientInfo) == "" || strings.TrimSpace(v.UserAgent) == "" {
		return errors.New("missing worker profile")
	}
	return nil
}
func Start(ctx context.Context, c Config) (_ *Pool, err error) {
	shares, err := c.Plan()
	if err != nil {
		return nil, err
	}
	for _, path := range []string{c.Binary, c.StateDir} {
		if !filepath.IsAbs(path) {
			return nil, errors.New("binary and state-dir require absolute paths")
		}
	}
	st, err := os.Stat(c.Binary)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Mode().Perm()&0111 == 0 {
		return nil, errors.New("worker must be an executable regular file")
	}
	if c.CoreADI != "" {
		if !filepath.IsAbs(c.CoreADI) {
			return nil, errors.New("coreadi requires an absolute path")
		}
		if _, err = os.Stat(c.CoreADI); err != nil {
			return nil, err
		}
	}
	if err = os.MkdirAll(c.StateDir, 0700); err != nil {
		return nil, err
	}
	real, e := filepath.EvalSymlinks(c.StateDir)
	if e != nil || real != filepath.Clean(c.StateDir) {
		return nil, errors.New("state-dir must not contain symlinks")
	}
	st, err = os.Stat(real)
	if err != nil {
		return nil, err
	}
	if st.Mode().Perm()&0077 != 0 {
		return nil, errors.New("state-dir must be private (0700)")
	}
	dir, err := os.MkdirTemp(c.StateDir, "run-")
	if err != nil {
		return nil, err
	}
	runCtx, cancel := context.WithCancel(ctx)
	p := &Pool{ctx: runCtx, cancel: cancel, dir: dir, client: &http.Client{Timeout: time.Second, Transport: &http.Transport{Proxy: nil}}}
	defer func() {
		if err != nil {
			p.Close()
		}
	}()
	factory := c.command
	if factory == nil {
		factory = exec.Command
	}
	for _, s := range shares {
		if runCtx.Err() != nil {
			return nil, runCtx.Err()
		}
		d := filepath.Join(dir, fmt.Sprintf("worker-%02d", s.Index))
		if err = os.Mkdir(d, 0700); err != nil {
			return nil, err
		}
		// Server-owned Tuned metadata selects the already-tested manual-capacity path.
		limits := map[string]any{"slots": s.Slots, "sessions": s.Sessions, "ws_vms": s.VMs, "queue_wait_seconds": c.Wait.Seconds(), "auto_capacity": map[string]any{"budget": map[string]int{"total_mib": 0, "ws_mib": 0, "post_mib": 0}, "tuned": true}}
		data, _ := json.Marshal(limits)
		if err = os.WriteFile(filepath.Join(d, "limits.json"), data, 0600); err != nil {
			return nil, err
		}
		addr, e := freeAddress()
		if e != nil {
			return nil, e
		}
		u, _ := url.Parse("http://" + addr)
		args := []string{"-listen", addr, "-slots", "1", "-sessions", "1", "-ws-vms", "0", "-memory", fmt.Sprint(s.GoMemoryMiB)}
		if c.CoreADI != "" {
			args = append(args, "-adi-binary", c.CoreADI)
		}
		cmd := factory(c.Binary, args...)
		cmd.Dir = d
		// Never inherit production passwords, panel configuration, or toolchain secrets.
		cmd.Env = []string{"PATH=/usr/bin:/bin", "PANEL_STATE_DIR=" + d, "GOMAXPROCS=" + fmt.Sprint(s.CPUs)}
		log, e := os.OpenFile(filepath.Join(d, "worker.log"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			return nil, e
		}
		ch := &child{cmd: cmd, url: u, exit: make(chan struct{}), log: log}
		out, e := cmd.StdoutPipe()
		if e != nil {
			log.Close()
			return nil, e
		}
		cmd.Stderr = cmd.Stdout
		if err = cmd.Start(); err != nil {
			log.Close()
			return nil, err
		}
		p.children = append(p.children, ch)
		ready := make(chan struct{})
		var once sync.Once
		drained := make(chan struct{})
		go func() {
			defer close(drained)
			scan := bufio.NewScanner(out)
			scan.Buffer(make([]byte, 4096), 1<<20)
			for scan.Scan() {
				line := scan.Text()
				fmt.Fprintln(log, line)
				if strings.Contains(line, "listening on "+addr+" ") {
					once.Do(func() { close(ready) })
				}
			}
		}()
		go func() {
			<-drained
			_ = cmd.Wait()
			ch.ready.Store(false)
			close(ch.exit)
			log.Close()
			cancel()
		}()
		select {
		case <-ready:
		case <-ch.exit:
			return nil, errors.New("worker exited before readiness; see private worker.log")
		case <-runCtx.Done():
			return nil, runCtx.Err()
		case <-time.After(20 * time.Second):
			return nil, errors.New("worker readiness timeout")
		}
		probe, stop := context.WithTimeout(runCtx, 2*time.Second)
		e = profile(probe, p.client, u.String())
		stop()
		if e != nil {
			return nil, fmt.Errorf("worker profile: %w", e)
		}
		select {
		case <-ch.exit:
			return nil, errors.New("worker exited during profile check")
		default:
			ch.ready.Store(true)
		}
	}
	transport := &http.Transport{Proxy: nil, MaxIdleConns: 1024, MaxIdleConnsPerHost: 256, ResponseHeaderTimeout: 12 * time.Second, IdleConnTimeout: 30 * time.Second, DialContext: (&net.Dialer{Timeout: 2 * time.Second, KeepAlive: 30 * time.Second}).DialContext}
	p.transport = transport
	proxies := make([]*httputil.ReverseProxy, len(p.children))
	for i, ch := range p.children {
		target := ch.url
		proxies[i] = &httputil.ReverseProxy{Transport: transport, Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target)
			r.Out.Host = target.Host
			for _, h := range []string{"Authorization", "Cookie", "Forwarded", "X-Forwarded-For", "X-Real-IP", "X-Forwarded-Host", "X-Forwarded-Proto"} {
				r.Out.Header.Del(h)
			}
		}, ErrorHandler: func(w http.ResponseWriter, r *http.Request, e error) {
			http.Error(w, "canary worker unavailable", http.StatusBadGateway)
		}}
	}
	p.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" && r.Method == "GET" {
			if !p.healthy() {
				http.Error(w, "canary unhealthy", 503)
				return
			}
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			fmt.Fprint(w, "ok")
			return
		}
		allowed := (r.Method == "POST" && r.URL.Path == "/v3/get_headers") || (r.Method == "GET" && (r.URL.Path == "/v3/client_info" || r.URL.Path == "/v3/provisioning_session"))
		if !allowed {
			http.NotFound(w, r)
			return
		}
		if !p.healthy() {
			http.Error(w, "canary unhealthy", 503)
			return
		}
		// Exactly one backend attempt: never replay a stateful POST or WS operation.
		i := (p.next.Add(1) - 1) % uint64(len(proxies))
		proxies[i].ServeHTTP(w, r)
	})
	go func() { <-runCtx.Done(); p.Close() }()
	return p, nil
}
func (p *Pool) healthy() bool {
	if p.closed.Load() || p.ctx.Err() != nil {
		return false
	}
	for _, ch := range p.children {
		if !ch.ready.Load() {
			return false
		}
	}
	return true
}
func (p *Pool) ServeHTTP(w http.ResponseWriter, r *http.Request) { p.handler.ServeHTTP(w, r) }
func (p *Pool) Done() <-chan struct{}                            { return p.ctx.Done() }
func (p *Pool) Close() {
	p.closeOnce.Do(func() {
		p.closed.Store(true)
		defer p.client.CloseIdleConnections()
		if p.transport != nil {
			defer p.transport.CloseIdleConnections()
		}
		p.cancel()
		for _, ch := range p.children {
			_ = ch.cmd.Process.Signal(syscall.SIGTERM)
		}
		deadline := time.NewTimer(8 * time.Second)
		defer deadline.Stop()
		for _, ch := range p.children {
			select {
			case <-ch.exit:
			case <-deadline.C:
				for _, c := range p.children {
					_ = c.cmd.Process.Kill()
				}
				for _, c := range p.children {
					<-c.exit
				}
				return
			}
		}
		p.client.CloseIdleConnections()
	})
}

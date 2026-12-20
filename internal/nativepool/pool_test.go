package nativepool

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

type fakeEngine struct{ seq atomic.Int64 }

func (*fakeEngine) Info() ([]byte, error) {
	return []byte(`{"client_info":"test-profile","user_agent":"test-agent"}`), nil
}
func (*fakeEngine) Headers(b []byte) ([]byte, Timing, error) {
	switch string(b) {
	case "pid":
		return []byte(strconv.Itoa(os.Getpid())), Timing{WallNS: 15, CPUNS: 7}, nil
	case "crash":
		os.Exit(7)
	case "slow":
		time.Sleep(200 * time.Millisecond)
	case "hang":
		time.Sleep(time.Minute)
	case "fail":
		return nil, Timing{CPUNS: -1}, errors.New("private error must not escape")
	}
	return b, Timing{WallNS: 15, CPUNS: 7}, nil
}
func (e *fakeEngine) Open() (Session, error) { return &fakeSession{id: e.seq.Add(1)}, nil }

type fakeSession struct {
	id int64
	n  int
}

func (s *fakeSession) Initial() []byte { return []byte(fmt.Sprintf("hello:%d:%d", os.Getpid(), s.id)) }
func (s *fakeSession) Step(b []byte) ([]byte, bool) {
	if string(b) == "hang" {
		time.Sleep(time.Minute)
	}
	s.n++
	return append([]byte(fmt.Sprintf("%d:%d:", os.Getpid(), s.id)), b...), s.n == 2
}
func (s *fakeSession) Close() {
	_ = os.WriteFile(fmt.Sprintf("closed-%d-%d", os.Getpid(), s.id), []byte("closed"), 0600)
}
func TestEngineHelper(t *testing.T) {
	idx := -1
	for i, a := range os.Args {
		if a == "--" {
			idx = i
			break
		}
	}
	if idx < 0 {
		return
	}
	f := flag.NewFlagSet("helper", flag.ExitOnError)
	socket := f.String("engine-worker-socket", "", "")
	parent := f.Int("engine-parent-pid", 0, "")
	f.String("adi-binary", "", "")
	_ = f.Parse(os.Args[idx+1:])
	if *parent != os.Getppid() || os.Getenv("PANEL_PASSWORD") != "" || os.Getenv("PANEL_PASSWORD_FILE") != "" {
		os.Exit(10)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := Serve(ctx, *socket, &fakeEngine{}, nil); err != nil {
		os.Exit(8)
	}
	os.Exit(0)
}
func config(t *testing.T) Config {
	t.Helper()
	exe, e := os.Executable()
	if e != nil {
		t.Fatal(e)
	}
	dir, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	return Config{Binary: exe, StateDir: dir, Processes: 2, CPUs: 4, Timeout: time.Second, command: func(_ string, args ...string) *exec.Cmd {
		return exec.Command(exe, append([]string{"-test.run=^TestEngineHelper$", "--"}, args...)...)
	}}
}
func TestOpaqueCallsResidentAndSessionOwnership(t *testing.T) {
	t.Setenv("PANEL_PASSWORD", "never-inherit")
	t.Setenv("PANEL_PASSWORD_FILE", "never-inherit")
	p, e := Start(context.Background(), config(t))
	if e != nil {
		t.Fatal(e)
	}
	defer p.Close()
	before := p.PIDs()
	if len(before) != 2 {
		t.Fatal(before)
	}
	seen := map[string]bool{}
	for i := 0; i < 12; i++ {
		b, tm, e := p.Headers([]byte("pid"))
		if e != nil || tm.CPUNS != 7 {
			t.Fatal(tm, e)
		}
		seen[string(b)] = true
	}
	if len(seen) != 2 {
		t.Fatal("not distributed", seen)
	}
	for _, id := range p.PIDs() {
		found := false
		for _, old := range before {
			if old == id {
				found = true
			}
		}
		if !found {
			t.Fatal("process spawned per request")
		}
	}
	raw := bytes.Repeat([]byte{0, 255, 3, 128}, 40000)
	b, _, e := p.Headers(raw)
	if e != nil || !bytes.Equal(b, raw) {
		t.Fatal("opaque bytes changed", e)
	}
	s1, e := p.Open()
	if e != nil {
		t.Fatal(e)
	}
	s2, e := p.Open()
	if e != nil {
		t.Fatal(e)
	}
	if bytes.Equal(s1.Initial(), s2.Initial()) {
		t.Fatal("sessions shared")
	}
	r1, end := s1.Step([]byte("first"))
	if end {
		t.Fatal("early close")
	}
	r2, end := s1.Step([]byte("second"))
	if !end || !bytes.Equal(bytes.SplitN(r1, []byte(":"), 3)[0], bytes.SplitN(r2, []byte(":"), 3)[0]) {
		t.Fatal("session migrated")
	}
	s1.Close()
	s2.Close()
	files, _ := filepath.Glob(filepath.Join(p.dir, "closed-*"))
	if len(files) != 2 {
		t.Fatal("close not acknowledged before return", files)
	}
	old := p.PIDs()
	_, _, e = p.Headers([]byte("fail"))
	if e == nil || e.Error() == "private error must not escape" {
		t.Fatal("error sanitization")
	}
	if len(old) != len(p.PIDs()) {
		t.Fatal("operation error killed healthy worker")
	}
	p.Close()
	total, ready := p.Status()
	if total != 2 || ready != 0 {
		t.Fatal(total, ready)
	}
	if _, e = os.Stat(p.dir); !os.IsNotExist(e) {
		t.Fatal("pool dir not cleaned")
	}
	t.Log("same two resident PIDs; opaque160KB preserved; CPU metadata from worker; distinct persistent WS handles; terminal/close acknowledged; secrets stripped; cleanup verified")
}
func TestCrashNoReplayAndRespawn(t *testing.T) {
	p, e := Start(context.Background(), config(t))
	if e != nil {
		t.Fatal(e)
	}
	defer p.Close()
	old := p.PIDs()
	if _, _, e = p.Headers([]byte("crash")); e == nil {
		t.Fatal("crashed operation transparently retried")
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		_, ready := p.Status()
		if ready == 2 {
			ids := p.PIDs()
			changed := false
			for _, id := range ids {
				if id != old[0] && id != old[1] {
					changed = true
				}
			}
			if changed {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("worker not respawned")
}
func TestDeadlineReapsBeforeReturn(t *testing.T) {
	p, e := Start(context.Background(), config(t))
	if e != nil {
		t.Fatal(e)
	}
	defer p.Close()
	g := p.slots[0].get()
	c, e := p.dial(g)
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	start := time.Now()
	if _, e = p.call(g, c, request{Op: opHeaders, Data: []byte("hang")}); e == nil {
		t.Fatal("missing deadline")
	}
	if time.Since(start) > 4*time.Second {
		t.Fatal("unbounded call")
	}
	select {
	case <-g.done:
	default:
		t.Fatal("capacity could be released while native work still runs")
	}
}
func TestCloseAndCancelNoOrphans(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	p, e := Start(ctx, config(t))
	if e != nil {
		t.Fatal(e)
	}
	gens := []*generation{p.slots[0].get(), p.slots[1].get()}
	cancel()
	p.Close()
	for _, g := range gens {
		select {
		case <-g.done:
		default:
			t.Fatal("orphan")
		}
	}
}
func TestRejectInvalidAndBoundedFrames(t *testing.T) {
	c := config(t)
	c.Processes = 0
	if _, e := Start(context.Background(), c); e == nil {
		t.Fatal("zero workers")
	}
	c = config(t)
	c.Binary = "/not/a/native/binary"
	if _, e := Start(context.Background(), c); e == nil {
		t.Fatal("missing binary")
	}
	var h [4]byte
	binary.BigEndian.PutUint32(h[:], maxFrame+1)
	var q request
	if e := readFrame(bytes.NewReader(h[:]), &q); e == nil {
		t.Fatal("oversize accepted")
	}
	left, right := net.Pipe()
	go func() { defer right.Close(); _ = writeFrame(right, request{Op: opHeaders, Data: []byte{0, 255, 127}}) }()
	defer left.Close()
	if e := readFrame(left, &q); e != nil || !bytes.Equal(q.Data, []byte{0, 255, 127}) {
		t.Fatal(q, e)
	}
	if e := writeAll(shortWriter{}, []byte("x")); e != io.ErrShortWrite {
		t.Fatal(e)
	}
}

type shortWriter struct{}

func (shortWriter) Write(b []byte) (int, error) { return 0, nil }

func TestPartialStartupFailureReapsPriorChildren(t *testing.T) {
	c := config(t)
	original := c.command
	var first *exec.Cmd
	var count int
	c.command = func(binary string, args ...string) *exec.Cmd {
		count++
		if count == 2 {
			return exec.Command("/bin/sh", "-c", "exit 7")
		}
		first = original(binary, args...)
		return first
	}
	p, e := Start(context.Background(), c)
	if e == nil || p != nil {
		t.Fatal("partial startup accepted")
	}
	if first == nil || first.ProcessState == nil || !first.ProcessState.Exited() {
		t.Fatal("prior child was not reaped")
	}
}

func TestMultiplexedOutOfOrderReplies(t *testing.T) {
	p, e := Start(context.Background(), config(t))
	if e != nil {
		t.Fatal(e)
	}
	defer p.Close()
	g := p.slots[0].get()
	slow := make(chan error, 1)
	go func() {
		r, e := p.call(g, g.client, request{Op: opHeaders, Data: []byte("slow")})
		if e == nil && string(r.Data) != "slow" {
			e = errors.New("wrong slow response")
		}
		slow <- e
	}()
	time.Sleep(30 * time.Millisecond)
	start := time.Now()
	r, e := p.call(g, g.client, request{Op: opHeaders, Data: []byte("fast")})
	if e != nil || string(r.Data) != "fast" || time.Since(start) > 150*time.Millisecond {
		t.Fatal("multiplexed request blocked or misrouted", e, string(r.Data))
	}
	if e = <-slow; e != nil {
		t.Fatal(e)
	}
}
func TestThreeThousandSessionsUseFixedTransportFDs(t *testing.T) {
	p, e := Start(context.Background(), config(t))
	if e != nil {
		t.Fatal(e)
	}
	defer p.Close()
	before, e := os.ReadDir("/dev/fd")
	if e != nil {
		t.Skip(e)
	}
	sessions := make([]Session, 3000)
	for i := range sessions {
		sessions[i], e = p.Open()
		if e != nil {
			t.Fatal(i, e)
		}
	}
	after, e := os.ReadDir("/dev/fd")
	if e != nil {
		t.Fatal(e)
	}
	if len(after) > len(before)+8 {
		t.Fatalf("FDs scaled with sessions: %d -> %d", len(before), len(after))
	}
	for _, s := range sessions {
		s.Close()
	}
	t.Logf("3000 logical native sessions, parent FDs %d -> %d, fixed resident connections", len(before), len(after))
}

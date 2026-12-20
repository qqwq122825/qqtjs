package nativepool

import (
	"net"
	"net/rpc"
	"qqtjs/internal/profiling"
	"testing"
	"time"
)

type profileEngine struct{ fakeEngine }

func (*profileEngine) HeadersProfiled(b []byte) ([]byte, Timing, error) {
	tr := &profiling.Trace{}
	tr.NS[7] = 123
	tr.Mode = 2
	return b, Timing{WallNS: 200, CPUNS: 100, Trace: tr}, nil
}
func (*profileEngine) Open() (Session, error) { return &profileSession{}, nil }

type profileSession struct{}

func (*profileSession) Initial() []byte              { return []byte("hello") }
func (*profileSession) Step(b []byte) ([]byte, bool) { return b, false }
func (*profileSession) Close()                       {}
func (*profileSession) StepProfiled(b []byte) ([]byte, bool, Timing) {
	tr := &profiling.Trace{}
	tr.NS[10] = 456
	return b, false, Timing{WallNS: 600, CPUNS: 300, Trace: tr}
}
func TestPrivateNativeTraceWire(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	go serveConn(b, &profileEngine{})
	c := rpc.NewClientWithCodec(&clientCodec{c: a})
	defer c.Close()
	q := request{Op: opHeaders, Data: []byte("unchanged-body")}
	r, e := exchange(c, q, time.Second)
	if e != nil || string(r.Data) != "unchanged-body" || r.Timing.Trace != nil {
		t.Fatal(r, e)
	}
	q.Profile = true
	r, e = exchange(c, q, time.Second)
	if e != nil || string(r.Data) != "unchanged-body" || r.Timing.Trace.NS[7] != 123 || r.Timing.Trace.Mode != 2 {
		t.Fatal(r, e)
	}
	_, e = exchange(c, request{Op: opOpen, Session: 1}, time.Second)
	if e != nil {
		t.Fatal(e)
	}
	r, e = exchange(c, request{Op: opStep, Session: 1, Data: []byte("same-step"), Profile: true}, time.Second)
	if e != nil || string(r.Data) != "same-step" || r.Timing.Trace.NS[10] != 456 || r.Timing.CPUNS != 300 {
		t.Fatal(r, e)
	}
	t.Log("private RPC preserves POST/WS body;numeric stages returned only when requested")
}

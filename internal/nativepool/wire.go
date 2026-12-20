// Package nativepool executes opaque engine calls in resident local processes.
// One multiplexed Unix connection per child carries independent calls/sessions.
package nativepool

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/rpc"
	"os"
	"path/filepath"
	"qqtjs/internal/profiling"
	"sync"
	"time"
)

const maxRequest = 256 << 10
const maxResponse = (4 << 20) + 4096
const maxFrame = 6 << 20
const (
	opInfo    = 1
	opHeaders = 2
	opOpen    = 3
	opStep    = 4
	opClose   = 5
)

type Timing struct {
	Trace  *profiling.Trace `json:"trace,omitempty"`
	WallNS int64            `json:"wall_ns"`
	CPUNS  int64            `json:"cpu_ns"`
}
type Session interface {
	Initial() []byte
	Step([]byte) ([]byte, bool)
	Close()
}
type Engine interface {
	Info() ([]byte, error)
	Headers([]byte) ([]byte, Timing, error)
	Open() (Session, error)
}
type Request struct {
	Profile bool   `json:"profile,omitempty"`
	Op      int    `json:"op"`
	Session uint64 `json:"session,omitempty"`
	Data    []byte `json:"data,omitempty"`
}
type Response struct {
	Data   []byte `json:"data,omitempty"`
	Timing Timing `json:"timing"`
	Closed bool   `json:"closed,omitempty"`
	Error  string `json:"error,omitempty"`
}
type request = Request
type response = Response
type operationError struct{ message string }

func (e operationError) Error() string { return e.message }
func writeAll(w io.Writer, b []byte) error {
	for len(b) > 0 {
		n, e := w.Write(b)
		if e != nil {
			return e
		}
		if n <= 0 {
			return io.ErrShortWrite
		}
		b = b[n:]
	}
	return nil
}
func writeFrame(w io.Writer, v any) error {
	b, e := json.Marshal(v)
	if e != nil {
		return e
	}
	if len(b) > maxFrame {
		return errors.New("engine frame too large")
	}
	var h [4]byte
	binary.BigEndian.PutUint32(h[:], uint32(len(b)))
	if e = writeAll(w, h[:]); e != nil {
		return e
	}
	return writeAll(w, b)
}
func readFrame(r io.Reader, v any) error {
	var h [4]byte
	if _, e := io.ReadFull(r, h[:]); e != nil {
		return e
	}
	n := binary.BigEndian.Uint32(h[:])
	if n == 0 || n > maxFrame {
		return errors.New("invalid engine frame size")
	}
	b := make([]byte, n)
	if _, e := io.ReadFull(r, b); e != nil {
		return e
	}
	return json.Unmarshal(b, v)
}

type requestFrame struct {
	Seq  uint64  `json:"seq"`
	Body Request `json:"body"`
}
type responseFrame struct {
	Seq      uint64   `json:"seq"`
	RPCError string   `json:"rpc_error,omitempty"`
	Body     Response `json:"body"`
}
type clientCodec struct {
	c    net.Conn
	body Response
}

func (c *clientCodec) WriteRequest(h *rpc.Request, v any) error {
	q, ok := v.(*Request)
	if !ok || len(q.Data) > maxRequest {
		return errors.New("invalid native request")
	}
	return writeFrame(c.c, requestFrame{Seq: h.Seq, Body: *q})
}
func (c *clientCodec) ReadResponseHeader(h *rpc.Response) error {
	var f responseFrame
	if e := readFrame(c.c, &f); e != nil {
		c.c.Close()
		return e
	}
	if len(f.Body.Data) > maxResponse || f.Body.Timing.WallNS < 0 || f.Body.Timing.CPUNS < -1 || !f.Body.Timing.Trace.Valid() {
		c.c.Close()
		return errors.New("invalid native response")
	}
	h.Seq = f.Seq
	h.Error = f.RPCError
	c.body = f.Body
	return nil
}
func (c *clientCodec) ReadResponseBody(v any) error {
	if v == nil {
		return nil
	}
	p, ok := v.(*Response)
	if !ok {
		return errors.New("invalid response type")
	}
	*p = c.body
	c.body = Response{}
	return nil
}
func (c *clientCodec) Close() error { return c.c.Close() }

type serverCodec struct {
	c    net.Conn
	body Request
}

func (c *serverCodec) ReadRequestHeader(h *rpc.Request) error {
	var f requestFrame
	if e := readFrame(c.c, &f); e != nil {
		return e
	}
	if len(f.Body.Data) > maxRequest {
		return errors.New("invalid native request")
	}
	h.Seq = f.Seq
	h.ServiceMethod = "Engine.Do"
	c.body = f.Body
	return nil
}
func (c *serverCodec) ReadRequestBody(v any) error {
	if v == nil {
		return nil
	}
	p, ok := v.(*Request)
	if !ok {
		return errors.New("invalid request type")
	}
	*p = c.body
	c.body = Request{}
	return nil
}
func (c *serverCodec) WriteResponse(h *rpc.Response, v any) error {
	r, _ := v.(*Response)
	var body Response
	if r != nil {
		body = *r
	}
	return writeFrame(c.c, responseFrame{Seq: h.Seq, RPCError: h.Error, Body: body})
}
func (c *serverCodec) Close() error { return c.c.Close() }

type sessionSlot struct {
	mu sync.Mutex
	s  Session
}
type wireService struct {
	engine   Engine
	mu       sync.Mutex
	sessions map[uint64]*sessionSlot
}

func (s *wireService) Do(q *Request, r *Response) error {
	r.Timing.CPUNS = -1
	var err error
	switch q.Op {
	case opInfo:
		if q.Session != 0 {
			return errors.New("invalid session")
		}
		r.Data, err = s.engine.Info()
	case opHeaders:
		if q.Session != 0 {
			return errors.New("invalid session")
		}
		if p, ok := s.engine.(interface {
			HeadersProfiled([]byte) ([]byte, Timing, error)
		}); q.Profile && ok {
			r.Data, r.Timing, err = p.HeadersProfiled(q.Data)
		} else {
			r.Data, r.Timing, err = s.engine.Headers(q.Data)
		}
	case opOpen:
		if q.Session == 0 {
			return errors.New("missing session id")
		}
		entry := &sessionSlot{}
		entry.mu.Lock()
		defer entry.mu.Unlock()
		s.mu.Lock()
		if s.sessions[q.Session] != nil {
			s.mu.Unlock()
			return errors.New("duplicate session")
		}
		s.sessions[q.Session] = entry
		s.mu.Unlock()
		entry.s, err = s.engine.Open()
		if err == nil && entry.s != nil {
			r.Data = entry.s.Initial()
			if len(r.Data) == 0 {
				err = errors.New("empty greeting")
			}
		} else if err == nil {
			err = errors.New("missing session")
		}
		if err != nil {
			if entry.s != nil {
				entry.s.Close()
				entry.s = nil
			}
			s.mu.Lock()
			delete(s.sessions, q.Session)
			s.mu.Unlock()
		}
	case opStep, opClose:
		s.mu.Lock()
		entry := s.sessions[q.Session]
		s.mu.Unlock()
		if entry == nil {
			if q.Op == opClose {
				r.Closed = true
				return nil
			}
			return errors.New("unknown session")
		}
		entry.mu.Lock()
		defer entry.mu.Unlock()
		if entry.s == nil {
			r.Closed = true
			return nil
		}
		if q.Op == opStep {
			if p, ok := entry.s.(interface {
				StepProfiled([]byte) ([]byte, bool, Timing)
			}); q.Profile && ok {
				r.Data, r.Closed, r.Timing = p.StepProfiled(q.Data)
			} else {
				r.Data, r.Closed = entry.s.Step(q.Data)
			}
		} else {
			r.Closed = true
		}
		if r.Closed || r.Data == nil {
			entry.s.Close()
			entry.s = nil
			r.Closed = true
			s.mu.Lock()
			delete(s.sessions, q.Session)
			s.mu.Unlock()
		}
	default:
		return errors.New("invalid native operation")
	}
	if err != nil {
		r.Error = "engine operation failed"
		r.Data = nil
	}
	if len(r.Data) > maxResponse {
		r.Data = nil
		r.Error = "engine response too large"
	}
	return nil
}
func (s *wireService) close() {
	s.mu.Lock()
	all := s.sessions
	s.sessions = map[uint64]*sessionSlot{}
	s.mu.Unlock()
	for _, e := range all {
		e.mu.Lock()
		if e.s != nil {
			e.s.Close()
			e.s = nil
		}
		e.mu.Unlock()
	}
}
func serveConn(c net.Conn, e Engine) {
	defer c.Close()
	service := &wireService{engine: e, sessions: map[uint64]*sessionSlot{}}
	defer service.close()
	server := rpc.NewServer()
	if err := server.RegisterName("Engine", service); err != nil {
		return
	}
	server.ServeCodec(&serverCodec{c: c})
}
func Serve(ctx context.Context, path string, e Engine, ready func()) error {
	if !filepath.IsAbs(path) {
		return errors.New("engine socket requires absolute path")
	}
	st, err := os.Stat(filepath.Dir(path))
	if err != nil {
		return err
	}
	if !st.IsDir() || st.Mode().Perm()&0077 != 0 {
		return errors.New("engine socket directory must be private")
	}
	if _, err = os.Lstat(path); !os.IsNotExist(err) {
		return errors.New("engine socket already exists")
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	defer ln.Close()
	defer os.Remove(path)
	if err = os.Chmod(path, 0600); err != nil {
		return err
	}
	var mu sync.Mutex
	conns := map[net.Conn]bool{}
	var wg sync.WaitGroup
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
		case <-done:
		}
		ln.Close()
		mu.Lock()
		for c := range conns {
			c.Close()
		}
		mu.Unlock()
	}()
	if ready != nil {
		ready()
	}
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				wg.Wait()
				return nil
			}
			return err
		}
		mu.Lock()
		conns[c] = true
		mu.Unlock()
		wg.Add(1)
		go func() { defer wg.Done(); defer func() { mu.Lock(); delete(conns, c); mu.Unlock() }(); serveConn(c, e) }()
	}
}
func exchange(c *rpc.Client, q request, timeout time.Duration) (response, error) {
	var r response
	if len(q.Data) > maxRequest {
		return r, errors.New("engine request too large")
	}
	done := make(chan *rpc.Call, 1)
	call := c.Go("Engine.Do", &q, &r, done)
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-call.Done:
		if call.Error != nil {
			return response{}, call.Error
		}
		if r.Error != "" {
			return r, operationError{r.Error}
		}
		return r, nil
	case <-timer.C:
		c.Close()
		<-call.Done
		return response{}, context.DeadlineExceeded
	}
}

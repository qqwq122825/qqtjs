// Package nativepool moves opaque engine calls to resident local processes.
// It never retries a computation or migrates a live session to another process.
package nativepool

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const maxRequest = 256 << 10         // existing transport maximum incoming body/frame
const maxResponse = (4 << 20) + 4096 // preserves native exported-state envelope
const maxFrame = 6 << 20             // JSON/base64 envelope, bounded before allocation
const (
	opInfo    = 1
	opHeaders = 2
	opOpen    = 3
	opStep    = 4
	opClose   = 5
)

type Timing struct {
	WallNS int64 `json:"wall_ns"`
	CPUNS  int64 `json:"cpu_ns"`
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
type request struct {
	Op   int    `json:"op"`
	Data []byte `json:"data,omitempty"`
}
type operationError struct{ message string }

func (e operationError) Error() string { return e.message }

type response struct {
	Data   []byte `json:"data,omitempty"`
	Timing Timing `json:"timing"`
	Closed bool   `json:"closed,omitempty"`
	Error  string `json:"error,omitempty"`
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

// Serve exposes only a private Unix socket inside an owner-only directory.
// A connection owns at most one session. Cleanup precedes terminal replies/EOF.
func Serve(ctx context.Context, path string, engine Engine, ready func()) error {
	if !filepath.IsAbs(path) {
		return errors.New("engine socket requires absolute path")
	}
	st, e := os.Stat(filepath.Dir(path))
	if e != nil {
		return e
	}
	if !st.IsDir() || st.Mode().Perm()&0077 != 0 {
		return errors.New("engine socket directory must be private")
	}
	if _, e = os.Lstat(path); !os.IsNotExist(e) {
		return errors.New("engine socket already exists")
	}
	ln, e := net.Listen("unix", path)
	if e != nil {
		return e
	}
	defer ln.Close()
	defer os.Remove(path)
	if e = os.Chmod(path, 0600); e != nil {
		return e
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
		c, e := ln.Accept()
		if e != nil {
			if ctx.Err() != nil {
				wg.Wait()
				return nil
			}
			return e
		}
		mu.Lock()
		conns[c] = true
		mu.Unlock()
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { mu.Lock(); delete(conns, c); mu.Unlock() }()
			serveConn(c, engine)
		}()
	}
}
func serveConn(c net.Conn, e Engine) {
	defer c.Close()
	var session Session
	defer func() {
		if session != nil {
			session.Close()
		}
	}()
	for {
		var q request
		if err := readFrame(c, &q); err != nil {
			return
		}
		if len(q.Data) > maxRequest {
			return
		}
		r := response{Timing: Timing{CPUNS: -1}}
		var err error
		switch q.Op {
		case opInfo:
			if session != nil {
				return
			}
			r.Data, err = e.Info()
		case opHeaders:
			if session != nil {
				return
			}
			r.Data, r.Timing, err = e.Headers(q.Data)
		case opOpen:
			if session != nil {
				return
			}
			session, err = e.Open()
			if err == nil && session != nil {
				r.Data = session.Initial()
				if len(r.Data) == 0 {
					session.Close()
					session = nil
					err = errors.New("missing initial message")
				}
			} else if err == nil {
				err = errors.New("missing session")
			}
		case opStep:
			if session == nil {
				return
			}
			r.Data, r.Closed = session.Step(q.Data)
			if r.Closed || r.Data == nil {
				session.Close()
				session = nil
				r.Closed = true
			}
		case opClose:
			if session != nil {
				session.Close()
				session = nil
			}
			r.Closed = true
		default:
			return
		}
		if err != nil {
			if q.Op == opOpen && session != nil {
				session.Close()
				session = nil
			}
			r.Error = "engine operation failed"
			r.Data = nil
		}
		if len(r.Data) > maxResponse {
			r = response{Error: "engine response too large", Closed: true}
			if session != nil {
				session.Close()
				session = nil
			}
		}
		if err := writeFrame(c, r); err != nil {
			return
		}
		if q.Op == opClose {
			return
		}
	}
}
func exchange(c net.Conn, q request, timeout time.Duration) (response, error) {
	var r response
	if len(q.Data) > maxRequest {
		return r, errors.New("engine request too large")
	}
	if err := c.SetDeadline(time.Now().Add(timeout)); err != nil {
		return r, err
	}
	if err := writeFrame(c, q); err != nil {
		return r, err
	}
	if err := readFrame(c, &r); err != nil {
		return r, err
	}
	if len(r.Data) > maxResponse || r.Timing.WallNS < 0 || r.Timing.CPUNS < -1 {
		return response{}, errors.New("invalid engine response")
	}
	if r.Error != "" {
		return r, operationError{r.Error}
	}
	return r, nil
}

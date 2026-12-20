// Package compute contains the test-only payload mappings. Never linked by the gateway.
package compute

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"io"
	"time"
	"unicode/utf8"

	"reception/internal/transport"
)

type Engine func(context.Context, int32, int32, int) (int64, bool)
type Worker struct {
	Name string
	Run  Engine
}

func Serve(name string, run Engine) {
	c := transport.Flags(false)
	flag.Parse()
	s := transport.New(*c, Worker{name, run})
	s.Run(s.Mux(), nil)
}

type options struct {
	Workload   string `json:"workload"`
	Iterations *int   `json:"iterations"`
	Delay      int    `json:"delay_ms"`
}
type postInput struct {
	ID   *string `json:"id"`
	Blob *string `json:"blob"`
	Echo *string `json:"echo"`
	A    *int32  `json:"a"`
	B    *int32  `json:"b"`
	options
}
type inputFrame struct {
	Step string  `json:"step"`
	B    *string `json:"X-Field-B"`
	C    *string `json:"X-Field-C"`
	options
}

// encoding/json struct matching alone would accept a changed field case.
// Check exact names and duplicate keys before decoding into the typed input.
func parse(raw []byte, dst any, keys ...string) bool {
	if !utf8.Valid(raw) {
		return false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if t, e := d.Token(); e != nil || t != json.Delim('{') {
		return false
	}
	allowed := map[string]bool{"workload": true, "iterations": true, "delay_ms": true}
	for _, k := range keys {
		allowed[k] = true
	}
	for d.More() {
		k, err := d.Token()
		key, ok := k.(string)
		if err != nil || !ok || !allowed[key] {
			return false
		}
		delete(allowed, key)
		var value json.RawMessage
		if d.Decode(&value) != nil || bytes.Equal(value, []byte("null")) {
			return false
		}
	}
	if _, e := d.Token(); e != nil || d.Decode(new(any)) != io.EOF {
		return false
	}
	return json.Unmarshal(raw, dst) == nil
}
func encode(body any) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(body)
	return bytes.TrimSuffix(b.Bytes(), []byte{'\n'})
}
func ok(body any, end bool) transport.Reply {
	return transport.Reply{Status: 200, Body: encode(body), End: end}
}

// Toy operands only: byte sums, not identities, credentials or external lookups.
func operand(s string) int32 {
	var n int32
	for i := 0; i < len(s); i++ {
		n += int32(s[i])
	}
	return n
}
func valid(s *string) bool { return s != nil && len(*s) > 0 && len(*s) <= 8192 }
func (w Worker) HTTP(ctx context.Context, method string, raw []byte) transport.Reply {
	if method == "GET" {
		return ok(map[string]string{"a": "sample-a", "b": "sample-b"}, false)
	}
	var q postInput
	if !parse(raw, &q, "id", "blob", "a", "b", "echo") {
		return transport.Fail(400, "bad_post")
	}
	if valid(q.ID) && valid(q.Blob) && q.A == nil && q.B == nil && q.Echo == nil {
		v, _, _, code := w.calculate(ctx, q.options, operand(*q.ID), operand(*q.Blob))
		if code != 200 {
			return transport.Fail(code, "compute")
		}
		return ok(map[string]any{"result": v, "X-Field-A": *q.ID, "X-Field-B": *q.Blob}, false)
	}
	// Optional, separate calibration input from the first handoff. Never changes the flat response above.
	if q.ID == nil && q.Blob == nil && q.A != nil && q.B != nil && q.Echo != nil && len(*q.Echo) <= 1024 {
		v, n, label, code := w.calculate(ctx, q.options, *q.A, *q.B)
		if code != 200 {
			return transport.Fail(code, "compute")
		}
		return ok(map[string]any{"result": v, "iterations": n, "workload": label, "echo": *q.Echo, "engine": w.Name}, false)
	}
	return transport.Fail(400, "bad_fields")
}

const fixture = "demo-07"

type session struct {
	worker   Worker
	previous int32
	fieldB   string
}

func (w Worker) Open(context.Context) (transport.Session, int) {
	state := &session{worker: w}
	return &transport.Dialogue{Hello: encode(map[string]string{"step": "S1", "X-Field-A": fixture}), Next: state.exchange}, 0
}
func (s *session) exchange(ctx context.Context, raw []byte) transport.Reply {
	var q inputFrame
	if !parse(raw, &q, "step", "X-Field-B", "X-Field-C") {
		return transport.Fail(400, "bad_frame")
	}
	if s.fieldB == "" {
		if q.Step != "F1" || !valid(q.B) || q.C != nil {
			return transport.Fail(400, "expected_F1")
		}
		v, _, _, code := s.worker.calculate(ctx, q.options, operand(fixture), operand(*q.B))
		if code != 200 {
			return transport.Fail(code, "compute")
		}
		s.previous = int32(v)
		s.fieldB = *q.B
		return ok(map[string]any{"step": "S2", "X-Field-A": fixture, "X-Field-B": s.fieldB, "result": v}, false)
	}
	if q.Step != "F2" || q.B != nil || !valid(q.C) {
		return transport.Fail(400, "expected_F2")
	}
	v, _, _, code := s.worker.calculate(ctx, q.options, s.previous, operand(*q.C))
	if code != 200 {
		return transport.Fail(code, "compute")
	}
	return ok(map[string]any{"step": "S3", "X-Field-A": fixture, "X-Field-B": s.fieldB, "X-Field-C": *q.C, "result": v}, true)
}
func (w Worker) calculate(ctx context.Context, o options, a, b int32) (int64, int, string, int) {
	if o.Delay < 0 || o.Delay > 3000 {
		return 0, 0, "", 400
	}
	var n int
	label := o.Workload
	if o.Iterations != nil {
		n = *o.Iterations
		if n < 1 || n > 10000000 || label != "" {
			return 0, 0, "", 400
		}
		label = "custom"
	} else {
		switch label {
		case "", "small":
			label = "small"
			n = 2048
		case "medium":
			n = 250000
		case "large":
			n = 4000000
		default:
			return 0, 0, "", 400
		}
	}
	if o.Delay > 0 {
		timer := time.NewTimer(time.Duration(o.Delay) * time.Millisecond)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return 0, 0, "", 504
		case <-timer.C:
		}
	}
	result, done := w.Run(ctx, a, b, n)
	if !done {
		return 0, 0, "", 504
	}
	return result, n, label, 200
}

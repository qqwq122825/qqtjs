// Package diagnostic provides opt-in bounded local diagnostics, never a public API.
package diagnostic

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const MaxRows = 10000
const Every = 10
const maxPayload = 256 << 10

type Row struct {
	NativeAccounting string             `json:"native_accounting,omitempty"`
	Protocol         string             `json:"protocol,omitempty"`
	Profiled         bool               `json:"profiled,omitempty"`
	NativeStages     map[string]float64 `json:"native_stages_ms,omitempty"`
	NativeStageCPU   map[string]float64 `json:"native_stage_thread_cpu_ms,omitempty"`
	Write            float64            `json:"write_ms,omitempty"`
	ChildWall        float64            `json:"child_wall_ms"`
	Dispatch         float64            `json:"rpc_and_dispatch_ms"`
	At               int64              `json:"at_ms"`
	Status           int                `json:"status"`
	Result           string             `json:"result"`
	Bytes            int                `json:"input_bytes"`
	Queue            float64            `json:"queue_ms"`
	Read             float64            `json:"read_ms"`
	Backend          float64            `json:"backend_ms"`
	Wall             float64            `json:"native_wall_ms"`
	CPU              float64            `json:"native_thread_cpu_ms"`
	Total            float64            `json:"total_ms"`
	Slots            int64              `json:"slots_in_use"`
	Sessions         int64              `json:"sessions_in_use"`
}
type event struct {
	row     Row
	payload []byte
}
type Recorder struct {
	captureBody  bool
	traceSeen    atomic.Int64
	wsSeen       atomic.Int64
	Dir          string
	until        time.Time
	events       chan event
	stop         chan struct{}
	done         chan struct{}
	once         sync.Once
	mu           sync.RWMutex
	active       bool
	seen         atomic.Int64
	sampled      atomic.Bool
	dropped      atomic.Int64
	written      atomic.Int64
	payloadSaved atomic.Bool
	writeErrors  atomic.Int64
}

// New creates owner-only run files. Empty base is off; no port is opened.
func New(base string, window time.Duration) (*Recorder, error) {
	return newRecorder(base, window, true)
}

// NewMetadata never saves input values. Default CLI diagnostics uses this mode.
func NewMetadata(base string, window time.Duration) (*Recorder, error) {
	return newRecorder(base, window, false)
}
func newRecorder(base string, window time.Duration, capture bool) (*Recorder, error) {
	if base == "" {
		return nil, nil
	}
	if window <= 0 || window > 30*time.Minute {
		return nil, errors.New("debug duration must be >0 and <=30m")
	}
	if err := os.MkdirAll(base, 0700); err != nil {
		return nil, err
	}
	st, err := os.Lstat(base)
	if err != nil {
		return nil, err
	}
	owner, ok := st.Sys().(*syscall.Stat_t)
	if !st.IsDir() || st.Mode().Perm()&0077 != 0 || !ok || owner.Uid != uint32(os.Geteuid()) {
		return nil, errors.New("debug directory must be owner-only, owned by service user, and not a symlink")
	}
	dir, err := os.MkdirTemp(base, "run-")
	if err != nil {
		return nil, err
	}
	file, err := os.OpenFile(filepath.Join(dir, "timings.jsonl"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return nil, err
	}
	r := &Recorder{captureBody: capture, Dir: dir, until: time.Now().Add(window), events: make(chan event, 256), stop: make(chan struct{}), done: make(chan struct{}), active: true}
	go r.write(file)
	return r, nil
}
func (r *Recorder) Close() {
	if r == nil {
		return
	}
	r.once.Do(func() { close(r.stop) })
	<-r.done
}

// Record never waits on disk. Only one request body may be queued, and only
// whitelisted identifier/adi_pb values are written; no HTTP metadata or replies.
func (r *Recorder) Record(row Row, body, reply []byte) {
	if r == nil {
		return
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if !r.active || time.Now().After(r.until) {
		return
	}
	n := int64(0)
	if row.Protocol == "WS" {
		n = r.wsSeen.Add(1)
	} else {
		n = r.seen.Add(1)
	}
	wantBody := r.captureBody && row.Protocol != "WS" && len(body) > 0 && len(body) <= maxPayload && row.Status == 200 && r.sampled.CompareAndSwap(false, true)
	if !wantBody && !row.Profiled && (n%Every != 1 || n > MaxRows*Every) {
		return
	}
	if len(reply) <= 32768 {
		var head struct {
			Result string `json:"result"`
		}
		if json.Unmarshal(reply, &head) == nil {
			switch head.Result {
			case "Headers", "GetHeadersError", "GiveStartProvisioningData", "GiveEndProvisioningData", "ProvisioningSuccess", "InvalidIdentifier", "StartProvisioningError", "EndProvisioningError", "Timeout":
				row.Result = head.Result
			default:
				row.Result = "other"
			}
		}
	}
	var raw []byte
	if wantBody {
		raw = append([]byte(nil), body...)
	}
	select {
	case r.events <- event{row, raw}:
	default:
		r.dropped.Add(1)
		if wantBody {
			r.sampled.Store(false)
		}
	}
}
func (r *Recorder) savePayload(raw []byte) {
	var input struct {
		Identifier string `json:"identifier"`
		AdiPb      string `json:"adi_pb"`
	}
	if json.Unmarshal(raw, &input) != nil || input.Identifier == "" || input.AdiPb == "" {
		r.sampled.Store(false)
		return
	}
	b, err := json.Marshal(input)
	if err != nil {
		r.writeErrors.Add(1)
		return
	}
	f, err := os.OpenFile(filepath.Join(r.Dir, "request.json"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		r.writeErrors.Add(1)
		return
	}
	_, err = f.Write(append(b, '\n'))
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		r.writeErrors.Add(1)
	} else {
		r.payloadSaved.Store(true)
	}
}
func (r *Recorder) summary(active bool) {
	b, err := json.Marshal(map[string]any{"active": active, "expires_at": r.until.UTC().Format(time.RFC3339), "observed_posts": r.seen.Load(), "observed_ws_steps": r.wsSeen.Load(), "native_trace_candidates": r.traceSeen.Load(), "capture_request": r.captureBody, "timing_rows": r.written.Load(), "dropped_rows": r.dropped.Load(), "request_saved": r.payloadSaved.Load(), "write_errors": r.writeErrors.Load(), "sample_every": Every, "max_rows": MaxRows})
	if err == nil {
		err = os.WriteFile(filepath.Join(r.Dir, "summary.next"), append(b, '\n'), 0600)
	}
	if err == nil {
		err = os.Rename(filepath.Join(r.Dir, "summary.next"), filepath.Join(r.Dir, "summary.json"))
	}
	if err != nil {
		r.writeErrors.Add(1)
	}
}
func (r *Recorder) write(file *os.File) {
	defer close(r.done)
	enc := json.NewEncoder(file)
	consume := func(e event) {
		if r.written.Load() < MaxRows {
			if err := enc.Encode(e.row); err != nil {
				r.writeErrors.Add(1)
			} else {
				r.written.Add(1)
			}
		}
		if e.payload != nil {
			r.savePayload(e.payload)
		}
	}
	timer := time.NewTimer(time.Until(r.until))
	defer timer.Stop()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	r.summary(true)
loop:
	for {
		select {
		case e := <-r.events:
			consume(e)
		case <-ticker.C:
			r.summary(true)
		case <-timer.C:
			break loop
		case <-r.stop:
			break loop
		}
	}
	r.mu.Lock()
	r.active = false
	r.mu.Unlock()
	for {
		select {
		case e := <-r.events:
			consume(e)
		default:
			_ = file.Close()
			r.summary(false)
			return
		}
	}
}

// RequestTrace selects at most one in ten operations and at most MaxRows traces.
// Call only for a POST or WS data frame, not a connection. No I/O or payload read.
func (r *Recorder) RequestTrace() bool {
	if r == nil {
		return false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if !r.active || time.Now().After(r.until) {
		return false
	}
	n := r.traceSeen.Add(1)
	return n <= MaxRows*Every && n%Every == 1
}

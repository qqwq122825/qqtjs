package monitor

import (
	"fmt"
	"io"
	"sync"
	"time"
)

const MaxWS = 8192

// VMBudget is a server-side envelope for native allocations, not the Go heap.
// Zero values mean uncalibrated: allow at most one WS VM. Never interpret 0 as infinity.
type VMBudget struct {
	Total int `json:"total_mib"`
	WS    int `json:"ws_mib"`
	Post  int `json:"post_mib"`
}

func (b VMBudget) Ceiling(slots int) int {
	if b == (VMBudget{}) {
		return 1
	}
	if b.Total <= 0 || b.Post <= 0 || b.WS <= 0 || b.Total > 1<<24 || b.Post > 1<<24 || b.WS > 1<<24 || slots < 1 || slots > 128 {
		return -1
	}
	left := int64(b.Total) - int64(slots)*int64(b.Post)
	if left < 0 {
		return -1
	}
	return min(MaxWS, int(left/int64(b.WS)))
}

type VMStats struct {
	Live            int     `json:"ws_vms_live"`
	Max             int     `json:"ws_vms"`
	Starting        int     `json:"ws_vms_starting"`
	Posts           int     `json:"vm_posts_inflight"`
	Starts          int64   `json:"ws_vm_start_total"`
	StartTimeouts   int64   `json:"ws_vm_start_timeout_total"`
	SlowestMS       float64 `json:"ws_vm_start_max_ms"`
	Expired         int64   `json:"ws_vm_idle_total"`
	SlotRejects     int64   `json:"slots_rejected_total"`
	SessionRejects  int64   `json:"sessions_rejected_total"`
	ResidentRejects int64   `json:"ws_vm_rejected_total"`
	StartRejects    int64   `json:"ws_start_rejected_total"`
	BudgetRejects   int64   `json:"vm_budget_rejected_total"`
}

// Hold the lock only across counters, never across a queue, a write or a native call.
// Publishing a new limit uses this same lock. Old work is charged until actual drop.
type vmState struct {
	costs Costs
	sync.Mutex
	VMStats
}

func (m *Meter) VMStats() VMStats {
	m.vm.Lock()
	defer m.vm.Unlock()
	v := m.vm.VMStats
	v.Max = m.Limits().WSVMs
	return v
}

// Slots already bound the number of simultaneous POST requests. Count them
// separately for transitions between two otherwise valid budget configurations.
func (m *Meter) BeginPost() bool {
	m.vm.Lock()
	defer m.vm.Unlock()
	l := m.Limits()
	if !l.ManualCapacity && l.VM.Total > 0 && (m.vm.Posts >= l.Slots || m.vm.Live > l.VM.Ceiling(m.vm.Posts+1)) {
		m.vm.BudgetRejects++
		return false
	}
	m.vm.Posts++
	return true
}

func (m *Meter) EndPost() {
	m.vm.Lock()
	m.vm.Posts--
	m.vm.Unlock()
}

// A successful reservation covers startup, idle time between frames and cleanup.
// Never wait for a VM while holding a compute slot: finish needs a slot to drain.
func (m *Meter) BeginWS() bool {
	m.vm.Lock()
	defer m.vm.Unlock()
	l := m.Limits()
	switch {
	case m.vm.Live >= l.WSVMs:
		m.vm.ResidentRejects++
	case !l.ManualCapacity && m.vm.Live >= l.VM.Ceiling(max(l.Slots, m.vm.Posts)):
		m.vm.BudgetRejects++
	case !l.ManualCapacity && m.vm.Starting >= max(1, l.Slots-1):
		// Keep one slot out of concurrent cold starts when possible.
		m.vm.StartRejects++
	default:
		m.vm.Live++
		m.vm.Starting++
		m.vm.Starts++
		return true
	}
	return false
}

func (m *Meter) Started(d time.Duration, timeout bool) {
	m.vm.Lock()
	m.vm.Starting--
	m.vm.SlowestMS = max(m.vm.SlowestMS, float64(d)/float64(time.Millisecond))
	if timeout {
		m.vm.StartTimeouts++
	}
	m.vm.Unlock()
}

func (m *Meter) EndWS() {
	m.vm.Lock()
	m.vm.Live--
	m.vm.Unlock()
}

func (m *Meter) SlotRejected()    { m.vm.Lock(); m.vm.SlotRejects++; m.vm.Unlock() }
func (m *Meter) SessionRejected() { m.vm.Lock(); m.vm.SessionRejects++; m.vm.Unlock() }
func (m *Meter) IdleExpired()     { m.vm.Lock(); m.vm.Expired++; m.vm.Unlock() }

func (v VMStats) writeMetrics(w io.Writer) {
	fmt.Fprintf(w, "service_ws_vms %d\nservice_ws_vm_limit %d\nservice_ws_vms_starting %d\nservice_vm_posts_inflight %d\n", v.Live, v.Max, v.Starting, v.Posts)
	fmt.Fprintf(w, "service_ws_vm_start_total %d\nservice_ws_vm_start_timeout_total %d\nservice_ws_vm_start_max_ms %g\nservice_ws_vm_idle_total %d\n", v.Starts, v.StartTimeouts, v.SlowestMS, v.Expired)
	for _, r := range []struct {
		name string
		n    int64
	}{
		{"slots", v.SlotRejects}, {"sessions", v.SessionRejects}, {"ws_vms", v.ResidentRejects},
		{"ws_start", v.StartRejects}, {"vm_budget", v.BudgetRejects},
	} {
		fmt.Fprintf(w, "service_admission_rejected_total{reason=%q} %d\n", r.name, r.n)
	}
}

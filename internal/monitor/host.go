package monitor

import (
	"github.com/shirou/gopsutil/v3/cpu"
	"github.com/shirou/gopsutil/v3/mem"
)

// One host sample per second, off the request path. Exclude guest time
// (already accounted for by user/nice) and count I/O wait as idle.
type times struct{ busy, all float64 }

func readCPU() times {
	rows, err := cpu.Times(false)
	if err != nil || len(rows) != 1 {
		return times{}
	}
	t := rows[0]
	busy := t.User + t.Nice + t.System + t.Irq + t.Softirq + t.Steal
	return times{busy, busy + t.Idle + t.Iowait}
}
func (t times) percent(prev times) float64 {
	delta := t.all - prev.all
	if prev.all <= 0 || delta <= 0 || t.busy < prev.busy {
		return -1
	}
	return min(100, 100*(t.busy-prev.busy)/delta)
}
func (s *Snapshot) host(prev times) times {
	current := readCPU()
	s.HostCPU = current.percent(prev)
	s.MemoryPct = -1
	if v, err := mem.VirtualMemory(); err == nil && v.Total > 0 && v.Available <= v.Total {
		s.MemoryTotal = v.Total
		s.MemoryUsed = v.Total - v.Available
		s.MemoryPct = 100 * float64(s.MemoryUsed) / float64(s.MemoryTotal)
	}
	return current
}

package monitor

import "math"

// Legacy service utilization includes configured limits, not rejection events.
// The panel uses HostCPU and MemoryPct directly, never this composite index.
func (s *Snapshot) measure() {
	s.Pressure = -1
	if s.Cores <= 0 || (!s.Single && s.Worker == nil) {
		s.Reason = "unavailable"
		return
	}
	cpu := s.CPU
	if s.Worker != nil {
		cpu += s.Worker.CPU
	}
	s.ServiceCPU = math.Max(0, cpu/float64(s.Cores))
	value := s.ServiceCPU
	s.Reason = "cpu"
	if s.HostCPU > value {
		value = s.HostCPU
		s.Reason = "host"
	}
	if s.MemoryPct > value {
		value = s.MemoryPct
		s.Reason = "memory"
	}
	consider := func(n, limit int64, reason string) {
		if limit == 0 {
			return
		}
		v := float64(n) * 100 / float64(limit)
		if v > value {
			value = v
			s.Reason = reason
		}
	}
	for _, node := range []*Node{&s.Node, s.Worker} {
		if node == nil {
			continue
		}
		consider(node.InFlight, node.Max, "slots")
		consider(node.Sessions, node.MaxSessions, "sessions")
		consider(node.Connections, node.MaxConnections, "connections")
	}
	s.Pressure = int(math.Min(100, math.Round(value)))
}

package monitor

import "testing"

func TestPressure(t *testing.T) {
	s := Snapshot{Single: true}
	s.Cores = 4
	s.Max = 32
	s.CPU = 200
	s.InFlight = 8
	s.measure()
	if s.Pressure != 50 || s.Reason != "cpu" {
		t.Fatal(s)
	}
	s.InFlight = 30
	s.measure()
	if s.Pressure != 94 || s.Reason != "slots" {
		t.Fatal(s)
	}
	s.R429 = 1
	s.Local429, s.Peer429 = 1, 1
	s.measure()
	if s.Pressure != 94 || s.Reason != "slots" {
		t.Fatal(s)
	}
	s.Single = false
	s.measure()
	if s.Pressure != -1 {
		t.Fatal(s)
	}
	s.Max = 0
	s.CPU = 180
	s.Worker = &Node{}
	s.Worker.CPU = 180
	s.measure()
	if s.Pressure != 90 {
		t.Fatal(s)
	}
}

func TestRejectionsDoNotChangeResourceReadings(t *testing.T) {
	s := Snapshot{Single: true, MemoryTotal: 32000, MemoryUsed: 17600}
	s.Cores, s.HostCPU, s.MemoryPct = 4, 42, 55
	s.CPU, s.Max, s.InFlight = 40, 4, 1
	for _, rate := range []float64{0, 0.025, 1} {
		s.R429 = rate
		s.measure()
		if s.HostCPU != 42 || s.MemoryPct != 55 || s.Pressure != 55 || s.Reason != "memory" {
			t.Fatal(s)
		}
	}
}

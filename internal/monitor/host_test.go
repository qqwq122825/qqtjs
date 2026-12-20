package monitor

import "testing"

func TestHostUsage(t *testing.T) {
	if got := (times{150, 400}).percent(times{100, 200}); got != 25 {
		t.Fatal(got)
	}
	if got := (times{150, 400}).percent(times{}); got != -1 {
		t.Fatal(got)
	}
	s := Snapshot{Single: true}
	s.Cores = 4
	s.CPU = 100
	s.HostCPU = 72
	s.MemoryPct = 91
	s.measure(false)
	if s.ServiceCPU != 25 || s.Pressure != 91 || s.Reason != "memory" {
		t.Fatal(s)
	}
	s.MemoryPct = 30
	s.measure(false)
	if s.Pressure != 72 || s.Reason != "host" {
		t.Fatal(s)
	}
	s.HostCPU = -1
	s.MemoryPct = -1
	s.measure(false)
	if s.Pressure != 25 || s.Reason != "cpu" {
		t.Fatal(s)
	}
}

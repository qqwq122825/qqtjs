package monitor

import "testing"

func TestPressure(t *testing.T) {
	s := Snapshot{Single: true}
	s.Cores = 4
	s.Max = 32
	s.CPU = 200
	s.InFlight = 8
	s.measure(false)
	if s.Pressure != 50 || s.Reason != "cpu" {
		t.Fatal(s)
	}
	s.InFlight = 30
	s.measure(false)
	if s.Pressure != 94 || s.Reason != "slots" {
		t.Fatal(s)
	}
	s.measure(true)
	if s.Pressure != 100 || s.Reason != "busy" {
		t.Fatal(s)
	}
	s.Single = false
	s.measure(false)
	if s.Pressure != -1 {
		t.Fatal(s)
	}
	s.Max = 0
	s.CPU = 180
	s.Worker = &Node{}
	s.Worker.CPU = 180
	s.measure(false)
	if s.Pressure != 90 {
		t.Fatal(s)
	}
}

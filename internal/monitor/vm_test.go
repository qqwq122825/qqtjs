package monitor

import (
	"sync"
	"testing"
	"time"
)

func TestWeightedVMResize(t *testing.T) {
	budget := VMBudget{Total: 1536, WS: 32, Post: 32}
	if budget.Ceiling(4) != 44 || (VMBudget{Total: 50}).Ceiling(1) != -1 || (VMBudget{Total: 1, Post: 2, WS: 1}).Ceiling(1) != -1 {
		t.Fatal("ceiling")
	}
	l := Limits{Slots: 4, WSVMs: 2, VM: VMBudget{Total: 6, WS: 1, Post: 1}}
	m := NewMeter(l, 10)
	for i := 0; i < 4; i++ {
		if !m.BeginPost() {
			t.Fatal(i)
		}
	}
	l.Slots = 1
	l.WSVMs = 5
	m.SetLimits(l)
	for i := 0; i < 2; i++ {
		if !m.BeginWS() {
			t.Fatal(i)
		}
		m.Started(time.Second, false)
	}
	if m.BeginWS() {
		t.Fatal("old POSTs still consume memory")
	}
	for i := 0; i < 4; i++ {
		m.EndPost()
	}
	for i := 0; i < 3; i++ {
		if !m.BeginWS() {
			t.Fatal(i)
		}
		m.Started(time.Second, false)
	}
	l.WSVMs = 2
	l.Slots = 4
	m.SetLimits(l)
	if !m.BeginPost() || m.BeginPost() {
		t.Fatal("undrained WS still lives")
	}
	m.EndPost()
	for i := 0; i < 5; i++ {
		m.EndWS()
	}
	if v := m.VMStats(); v.BudgetRejects != 2 || v.Live != 0 || v.Posts != 0 {
		t.Fatal(v)
	}
	l.WSVMs = 0
	m.SetLimits(l)
	if m.BeginWS() {
		t.Fatal("zero must disable WS allocation")
	}
}

func TestVMConcurrentCapacity(t *testing.T) {
	l := Limits{Slots: 4, WSVMs: 10, VM: VMBudget{Total: 14, WS: 1, Post: 1}}
	m := NewMeter(l, 1024)
	var wg sync.WaitGroup
	for i := 0; i < 256; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if m.BeginWS() && m.VMStats().Live > 3 {
				t.Error("start reserve exceeded")
			}
		}()
	}
	wg.Wait()
	if v := m.VMStats(); v.Starting != 3 || v.StartRejects != 253 {
		t.Fatal(v)
	}
	for i := 0; i < 3; i++ {
		m.Started(time.Millisecond, false)
	}
	for i := 0; i < 256; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if m.BeginWS() {
				m.Started(time.Millisecond, false)
			}
			if m.VMStats().Live > 10 {
				t.Error("over limit")
			}
		}()
	}
	wg.Wait()
	v := m.VMStats()
	if v.Starting != 0 || v.Live > 10 || v.Live < 3 {
		t.Fatal(v)
	}
	for i := 0; i < v.Live; i++ {
		m.EndWS()
	}
}

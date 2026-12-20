package transport

import (
	"context"
	"qqtjs/internal/monitor"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestEventWaitReleaseNoOversubscription(t *testing.T) {
	s := New(Config{Slots: 1}, timedFixture{200})
	s.Meter.Slots.Take()
	var wg sync.WaitGroup
	var live, peak, done atomic.Int64
	wg.Add(128)
	for i := 0; i < 128; i++ {
		go func() {
			defer wg.Done()
			if !s.waitSlot(context.Background(), time.Now().Add(3*time.Second)) {
				return
			}
			n := live.Add(1)
			for {
				old := peak.Load()
				if n <= old || peak.CompareAndSwap(old, n) {
					break
				}
			}
			time.Sleep(100 * time.Microsecond)
			live.Add(-1)
			s.Meter.Slots.Release()
			done.Add(1)
		}()
	}
	time.Sleep(10 * time.Millisecond)
	s.Meter.Slots.Release()
	wg.Wait()
	if done.Load() != 128 || peak.Load() != 1 || s.Meter.Slots.Used() != 0 {
		t.Fatal(done.Load(), peak.Load(), s.Meter.Slots.Used())
	}
	t.Log("128 queued calls handed off one-at-a-time;no over-admission or leaked tickets")
}
func TestEventWaitLiveIncreaseAndDrain(t *testing.T) {
	s := New(Config{Slots: 1}, timedFixture{200})
	s.Meter.Slots.Take()
	acquired := make(chan bool, 32)
	for i := 0; i < 32; i++ {
		go func() { acquired <- s.waitSlot(context.Background(), time.Now().Add(2*time.Second)) }()
	}
	time.Sleep(10 * time.Millisecond)
	s.Meter.SetLimits(monitor.Limits{Slots: 33})
	for i := 0; i < 32; i++ {
		select {
		case ok := <-acquired:
			if !ok {
				t.Fatal("resize wake lost")
			}
		case <-time.After(time.Second):
			t.Fatal("resize did not wake all free capacity")
		}
	}
	if s.Meter.Slots.Used() != 33 {
		t.Fatal("resize count", s.Meter.Slots.Used())
	}
	for i := 0; i < 33; i++ {
		s.Meter.Slots.Release()
	}
	s.Meter.SetLimits(monitor.Limits{Slots: 1})
	s.Meter.Slots.Take()
	for i := 0; i < 32; i++ {
		go func() { acquired <- s.waitSlot(context.Background(), time.Now().Add(3*time.Second)) }()
	}
	time.Sleep(10 * time.Millisecond)
	s.stopping.Store(true)
	s.Meter.Slots.Notify()
	for i := 0; i < 32; i++ {
		select {
		case ok := <-acquired:
			if ok {
				t.Fatal("admitted during stop")
			}
		case <-time.After(time.Second):
			t.Fatal("drain wake lost")
		}
	}
	s.Meter.Slots.Release()
	t.Log("live increase fills new capacity;drain wakes all without polling")
}
func TestEventWaitCancelAndLostReleaseWindow(t *testing.T) {
	s := New(Config{Slots: 1}, timedFixture{200})
	s.Meter.Slots.Take()
	s.Meter.Slots.Release()
	if !s.waitSlot(context.Background(), time.Now().Add(time.Second)) {
		t.Fatal("release before registration lost")
	}
	s.Meter.Slots.Release()
	s.Meter.Slots.Take()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if s.waitSlot(ctx, time.Now().Add(time.Second)) || s.Meter.Slots.Used() != 1 {
		t.Fatal("cancel admitted or changed count")
	}
	s.Meter.Slots.Release()
}

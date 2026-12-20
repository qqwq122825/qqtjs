package transport

import (
	"context"
	"fmt"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestSaturatedQueueCPUObservation(t *testing.T) {
	const n = 512
	s := New(Config{Slots: 1}, timedFixture{200})
	if !s.Meter.Slots.Take() {
		t.Fatal("take")
	}
	defer s.Meter.Slots.Release()
	cpu := func() float64 {
		var u syscall.Rusage
		if err := syscall.Getrusage(syscall.RUSAGE_SELF, &u); err != nil {
			t.Fatal(err)
		}
		return float64(u.Utime.Sec+u.Stime.Sec)*1000 + float64(u.Utime.Usec+u.Stime.Usec)/1000
	}
	ready := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(n)
	failed := make(chan bool, n)
	before := cpu()
	start := time.Now()
	deadline := start.Add(600 * time.Millisecond)
	for i := 0; i < n; i++ {
		go func() { defer wg.Done(); <-ready; failed <- s.waitSlot(context.Background(), deadline) }()
	}
	close(ready)
	wg.Wait()
	elapsed := time.Since(start)
	after := cpu()
	for i := 0; i < n; i++ {
		if <-failed {
			t.Fatal("acquired occupied slot")
		}
	}
	if s.Meter.Slots.Used() != 1 {
		t.Fatal("slot count changed")
	}
	fmt.Printf("QUEUE_CPU waiters=%d interval_ms=600 cpu_ms=%.3f elapsed_ms=%.3f acquired=0 used=1\n", n, after-before, float64(elapsed)/float64(time.Millisecond))
}

//go:build !mockworker

package worker

import (
	"qqtjs/internal/monitor"
	"qqtjs/internal/nativepool"
	"qqtjs/internal/profiling"
	"sync/atomic"
	"time"
)

var residentEngines atomic.Pointer[nativepool.Pool]

func engineInfo() ([]byte, error) {
	if p := residentEngines.Load(); p != nil {
		return p.Info()
	}
	return engineClientInfo()
}
func engineSessionOpen() (engineSession, error) {
	if p := residentEngines.Load(); p != nil {
		return p.Open()
	}
	return engineOpen()
}
func engineHeadersMeasured(raw []byte, profile bool) ([]byte, monitor.ComputeTime, error) {
	if p := residentEngines.Load(); p != nil {
		start := time.Now()
		var b []byte
		var t nativepool.Timing
		var e error
		if profile {
			b, t, e = p.HeadersProfiled(raw)
		} else {
			b, t, e = p.Headers(raw)
		}
		return b, monitor.ComputeTime{Wall: time.Since(start), CPU: time.Duration(t.CPUNS), ChildWall: time.Duration(t.WallNS), Trace: t.Trace}, e
	}
	var b []byte
	var err error
	var tr *profiling.Trace
	t := monitor.TimeCompute(func() {
		if profile {
			b, tr, err = engineHeadersProfiled(raw)
		} else {
			b, err = engineHeaders(raw)
		}
	})
	t.Trace = tr
	return b, t, err
}

func engineStepMeasured(eng engineSession, raw []byte, profile bool) ([]byte, bool, monitor.ComputeTime) {
	if p, ok := eng.(interface {
		StepProfiled([]byte) ([]byte, bool, nativepool.Timing)
	}); profile && ok {
		started := time.Now()
		b, closed, t := p.StepProfiled(raw)
		return b, closed, monitor.ComputeTime{Wall: time.Since(started), ChildWall: time.Duration(t.WallNS), CPU: time.Duration(t.CPUNS), Trace: t.Trace}
	}
	b, closed := eng.Step(raw)
	return b, closed, monitor.ComputeTime{CPU: -1}
}

//go:build !mockworker

package worker

import (
	"qqtjs/internal/monitor"
	"qqtjs/internal/nativepool"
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
func engineHeadersMeasured(raw []byte) ([]byte, monitor.ComputeTime, error) {
	if p := residentEngines.Load(); p != nil {
		start := time.Now()
		b, t, e := p.Headers(raw)
		return b, monitor.ComputeTime{Wall: time.Since(start), CPU: time.Duration(t.CPUNS), ChildWall: time.Duration(t.WallNS)}, e
	}
	var b []byte
	var err error
	t := monitor.TimeCompute(func() { b, err = engineHeaders(raw) })
	return b, t, err
}

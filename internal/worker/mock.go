//go:build mockworker

// Package worker selects a backend at build time. The default is the frozen fixture.
package worker

import (
	"context"
	"net/http"

	"qqtjs/internal/compute"
	"qqtjs/internal/kernel"
	"qqtjs/internal/monitor"
	"qqtjs/internal/transport"
)

const Name = kernel.Name

func New() transport.Backend {
	return timedMock{compute.Worker{Name: Name, Run: kernel.Run}}
}

// Exercise elapsed and CPU clocks against deterministic synthetic work.
type timedMock struct{ compute.Worker }

func (m timedMock) HTTP(ctx context.Context, method string, raw []byte) transport.Reply {
	if method != http.MethodPost {
		return m.Worker.HTTP(ctx, method, raw)
	}
	var r transport.Reply
	timing := monitor.TimeCompute(func() { r = m.Worker.HTTP(ctx, method, raw) })
	r.Compute = timing
	return r
}

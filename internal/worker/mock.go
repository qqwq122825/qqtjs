//go:build !customworker

// Package worker selects a backend at build time. The default is the frozen fixture.
package worker

import (
	"qqtjs/internal/compute"
	"qqtjs/internal/kernel"
	"qqtjs/internal/transport"
)

const Name = kernel.Name

func New() transport.Backend {
	return compute.Worker{Name: Name, Run: kernel.Run}
}

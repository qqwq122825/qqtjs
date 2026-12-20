//go:build !cgo || mockworker

package worker

import (
	"errors"
	"qqtjs/internal/nativepool"
	"time"
)

func StartNativeProcesses(n, cpus int, state string, timeout time.Duration) (*nativepool.Pool, error) {
	if n == 1 {
		return nil, nil
	}
	return nil, errors.New("resident native engines require the native cgo build, not mock/nocgo")
}
func ServeNativeProcess(socket string, parent int) error {
	return errors.New("native cgo build required")
}

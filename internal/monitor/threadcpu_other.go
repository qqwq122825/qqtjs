//go:build !linux && !darwin

package monitor

import "time"

func threadCPU() time.Duration { return -1 }

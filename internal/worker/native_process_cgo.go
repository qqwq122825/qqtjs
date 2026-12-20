//go:build cgo && !mockworker

package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"qqtjs/internal/monitor"
	"qqtjs/internal/nativepool"
	"qqtjs/internal/profiling"
	"syscall"
	"time"
)

func StartNativeProcesses(n, cpus int, state string, timeout time.Duration) (*nativepool.Pool, error) {
	if n == 1 {
		return nil, nil
	}
	if n < 1 {
		return nil, errors.New("engine-processes must be positive")
	}
	path := *adiBinary
	if path == "" {
		for _, candidate := range []string{"CoreADI-26.x86_64", "assets/CoreADI-26.x86_64", "bin/CoreADI-26.x86_64"} {
			if st, e := os.Stat(candidate); e == nil && st.Mode().IsRegular() {
				path = candidate
				break
			}
		}
	}
	if path == "" {
		return nil, errors.New("resident native processes require a CoreADI path")
	}
	path, e := filepath.Abs(path)
	if e != nil {
		return nil, e
	}
	exe, e := os.Executable()
	if e != nil {
		return nil, e
	}
	state, e = filepath.Abs(state)
	if e != nil {
		return nil, e
	}
	p, e := nativepool.Start(context.Background(), nativepool.Config{Binary: exe, CoreADI: path, StateDir: state, Processes: n, CPUs: cpus, Timeout: max(10*time.Second, timeout+5*time.Second)})
	if e != nil {
		return nil, e
	}
	residentEngines.Store(p)
	return p, nil
}

type nativeAdapter struct{}

func (nativeAdapter) Info() ([]byte, error) { return engineClientInfo() }
func (nativeAdapter) Headers(raw []byte) ([]byte, nativepool.Timing, error) {
	var b []byte
	var e error
	t := monitor.TimeCompute(func() { b, e = engineHeaders(raw) })
	return b, nativepool.Timing{WallNS: int64(t.Wall), CPUNS: int64(t.CPU)}, e
}
func (nativeAdapter) Open() (nativepool.Session, error) { return engineOpen() }
func ServeNativeProcess(socket string, parent int) error {
	if parent < 2 || os.Getppid() != parent {
		return errors.New("native engine parent unavailable")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	// No inherited panel/password environment and no public listener. Also avoid
	// orphaned children when a supervisor kills the coordinator without defers.
	go func() {
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if os.Getppid() != parent {
					os.Exit(0)
				}
			}
		}
	}()
	return nativepool.Serve(ctx, socket, nativeAdapter{}, func() { fmt.Printf("resident native engine ready pid=%d\n", os.Getpid()) })
}

func (nativeAdapter) HeadersProfiled(raw []byte) ([]byte, nativepool.Timing, error) {
	var b []byte
	var e error
	var tr *profiling.Trace
	t := monitor.TimeCompute(func() { b, tr, e = engineHeadersProfiled(raw) })
	return b, nativepool.Timing{WallNS: int64(t.Wall), CPUNS: int64(t.CPU), Trace: tr}, e
}

// qqtjs-canary is a loopback-only multi-process experiment, not a production replacement.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"qqtjs/internal/canary"
	"runtime"
	"syscall"
	"time"
)

func main() {
	var c canary.Config
	flag.StringVar(&c.Binary, "worker-binary", "/opt/qqtjs/bin/qqtjs", "existing native worker executable")
	flag.StringVar(&c.CoreADI, "coreadi", "/opt/qqtjs/CoreADI-26.x86_64", "existing CoreADI file")
	flag.StringVar(&c.Listen, "listen", "127.0.0.1:18080", "loopback-only experiment entry")
	flag.StringVar(&c.StateDir, "state-dir", "", "private absolute canary-only state directory (required when starting)")
	flag.IntVar(&c.Workers, "workers", 4, "isolated child processes")
	flag.IntVar(&c.Slots, "slots", 88, "total slots, divided across all children")
	flag.IntVar(&c.Sessions, "sessions", 3000, "total WS sessions")
	flag.IntVar(&c.VMs, "ws-vms", 3000, "total resident WS VM limit")
	flag.IntVar(&c.CPUs, "cpus", runtime.NumCPU(), "total Go execution budget (not a cgo CPU cap)")
	flag.IntVar(&c.GoMemoryMiB, "go-memory-mib", 1024, "total Go soft budget, excludes native VM memory")
	flag.DurationVar(&c.Wait, "queue-wait", 3*time.Second, "worker slot queue wait")
	plan := flag.Bool("plan", false, "print exact allocation without starting or writing anything")
	flag.Parse()
	shares, err := c.Plan()
	if err != nil {
		log.Fatal(err)
	}
	if *plan {
		_ = json.NewEncoder(os.Stdout).Encode(shares)
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// Reserve the frontend before starting children. Never take over an occupied port.
	ln, err := net.Listen("tcp", c.Listen)
	if err != nil {
		log.Fatal(err)
	}
	p, err := canary.Start(ctx, c)
	if err != nil {
		ln.Close()
		log.Fatal(err)
	}
	defer p.Close()
	srv := &http.Server{Handler: p, ReadHeaderTimeout: 2 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 8 << 10}
	go func() {
		select {
		case <-ctx.Done():
		case <-p.Done():
		}
		p.Close()
		timeout, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(timeout)
	}()
	fmt.Printf("canary ready listen=%s pids=%v state=%s production_unchanged=true\n", ln.Addr(), p.PIDs(), p.Dir())
	if err = srv.Serve(ln); err != nil && err != http.ErrServerClosed {
		log.Print(err)
		os.Exit(1)
	}
}

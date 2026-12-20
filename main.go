// Single-project entry point: Go HTTP/WS, panel and the replaceable computation
// are on one public port. Optional private resident native processes preserve
// the same global capacity, panel and business protocol.
package main

import (
	"flag"
	"log"
	"os"
	"qqtjs/internal/diagnostic"
	"qqtjs/internal/load"
	"qqtjs/internal/panel"
	"qqtjs/internal/transport"
	"qqtjs/internal/worker"
	"runtime"
	"time"
)

var defaultHost = "127.0.0.1"

func main() {
	if len(os.Args) > 1 && os.Args[1] == "bench" {
		os.Args = append(os.Args[:1], os.Args[2:]...)
		load.Run()
		return
	}
	port := os.Getenv("PORT")
	if port == "" {
		port = "8090"
	}
	c := transport.FlagsAt(false, defaultHost+":"+port)
	engines := flag.Int("engine-processes", 1, "resident native processes (1 keeps in-process mode)")
	engineCPUs := flag.Int("engine-go-cpus", runtime.GOMAXPROCS(0), "total Go execution budget divided across native children")
	socket := flag.String("engine-worker-socket", "", "internal private native engine Unix socket")
	parent := flag.Int("engine-parent-pid", 0, "internal native engine parent PID")
	debugDir := flag.String("debug-dir", "", "owner-only local diagnostics directory (off by default)")
	debugCapture := flag.Bool("debug-capture-request", false, "explicitly save one filtered sensitive POST fixture (default metadata only)")
	debugWindow := flag.Duration("debug-duration", 15*time.Minute, "diagnostic capture window (maximum30m)")
	flag.Parse()
	if *socket != "" {
		if err := worker.ServeNativeProcess(*socket, *parent); err != nil {
			log.Fatal(err)
		}
		return
	}
	if *engines < 1 {
		log.Fatal("engine-processes must be positive")
	}
	if err := c.Validate(false); err != nil {
		log.Fatal(err)
	}
	state := os.Getenv("PANEL_STATE_DIR")
	if state == "" {
		state = ".run"
	}
	pool, err := worker.StartNativeProcesses(*engines, *engineCPUs, state, c.Timeout)
	if err != nil {
		log.Fatal(err)
	}
	if pool != nil {
		defer pool.Close()
	}
	app := transport.New(*c, worker.New())
	var capture *diagnostic.Recorder
	if *debugCapture {
		capture, err = diagnostic.New(*debugDir, *debugWindow)
	} else {
		capture, err = diagnostic.NewMetadata(*debugDir, *debugWindow)
	}
	if err != nil {
		log.Fatal(err)
	}
	if capture != nil {
		defer capture.Close()
		app.Debug = capture
		log.Printf("bounded private POST/WS duration diagnostics enabled at %s; window=%s; no public debug endpoint", capture.Dir, *debugWindow)
	}
	if pool != nil {
		app.Meter.EngineStatus = pool.Status
		app.Meter.EngineRSS = pool.RSS
	}
	app.Meter.Single = true
	ui := panel.New()
	app.Permit = ui.Permit
	mux := app.Mux(ui.Protect)
	ui.Register(mux)
	ui.RegisterLimits(mux, app, flag.CommandLine)
	if pool == nil {
		log.Printf("single process, worker=%s, /panel on same port", worker.Name)
	} else {
		log.Printf("unified Go coordinator, worker=%s, resident native engines=%d pids=%v; global capacity and /panel on same port", worker.Name, *engines, pool.PIDs())
	}
	app.Run(mux, nil)
}

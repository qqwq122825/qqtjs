// Single-project entry point: Go HTTP/WS, panel and the replaceable computation
// are in one process. There is no loopback Worker socket in this mode.
package main

import (
	"flag"
	"log"
	"os"
	"qqtjs/internal/load"
	"qqtjs/internal/panel"
	"qqtjs/internal/transport"
	"qqtjs/internal/worker"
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
	flag.Parse()
	if err := c.Validate(false); err != nil {
		log.Fatal(err)
	}
	app := transport.New(*c, worker.New())
	app.Meter.Single = true
	ui := panel.New()
	app.Permit = ui.Permit
	mux := app.Mux(ui.Protect)
	ui.Register(mux)
	ui.RegisterLimits(mux, app, flag.CommandLine)
	log.Printf("single process, worker=%s, /panel on same port", worker.Name)
	app.Run(mux, nil)
}

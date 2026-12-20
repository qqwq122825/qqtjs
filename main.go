// Single-project entry point: Go HTTP/WS, panel and the replaceable computation
// are in one process. There is no loopback Worker socket in this mode.
package main

import (
	"flag"
	"log"
	"os"
	"reception/internal/compute"
	"reception/internal/kernel"
	"reception/internal/load"
	"reception/internal/panel"
	"reception/internal/transport"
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
	app := transport.New(*c, compute.Worker{Name: kernel.Name, Run: kernel.Run})
	app.Meter.Single = true
	ui := panel.New()
	app.Permit = ui.Permit
	mux := app.Mux(ui.Protect)
	ui.Register(mux)
	log.Printf("single process, kernel=%s, /panel on same port", kernel.Name)
	app.Run(mux, nil)
}

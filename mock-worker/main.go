// Standalone backend for the optional gateway integration mode.
package main

import (
	"flag"

	"qqtjs/internal/transport"
	"qqtjs/internal/worker"
)

func main() {
	c := transport.Flags(false)
	flag.Parse()
	s := transport.New(*c, worker.New())
	s.Run(s.Mux(), nil)
}

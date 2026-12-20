package main

import (
	"reception/internal/compute"
	"reception/internal/kernel"
)

var run = kernel.Run

func main() { compute.Serve(kernel.Name, run) }

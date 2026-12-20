//go:build !mockworker

package worker

import "os"

func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

// engineSession is the per-connection provisioning session implemented by the
// in-process engine (cgo) or by the no-cgo stub.
type engineSession interface {
	Initial() []byte
	Step(raw []byte) (reply []byte, closed bool)
	Close()
}

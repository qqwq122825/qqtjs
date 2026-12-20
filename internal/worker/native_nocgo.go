//go:build !cgo && !mockworker

package worker

import (
	"errors"
	"flag"
	"qqtjs/internal/profiling"
)

var _ = flag.String("adi-binary", envOr("QQTJS_ADI_BINARY", ""), "path to the Apple ADI binary (e.g. CoreADI-26.x86_64)")

var errNoCGO = errors.New("built without cgo: in-process engine unavailable")

func engineInit() error                    { return errNoCGO }
func engineClientInfo() ([]byte, error)    { return nil, errNoCGO }
func engineHeaders([]byte) ([]byte, error) { return nil, errNoCGO }

func engineOpen() (engineSession, error) { return nil, errNoCGO }

func engineHeadersProfiled([]byte) ([]byte, *profiling.Trace, error) { return nil, nil, errNoCGO }

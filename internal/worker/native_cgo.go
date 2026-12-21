//go:build cgo && !mockworker

package worker

/*
#cgo LDFLAGS: -L${SRCDIR}/../../bin -lanisette_ffi
#cgo linux LDFLAGS: -lm -ldl -lpthread -lrt -lutil
#include <stdlib.h>
#include <stdint.h>
unsigned int anisette_profile_capabilities_v2(void);
char* anisette_headers_profiled(const unsigned char*, size_t, uint64_t*, size_t);
char* anisette_session_step_profiled(void*, const unsigned char*, size_t, uint64_t*, size_t);

char* anisette_client_info(void);
char* anisette_headers(const unsigned char* body, size_t len);
int anisette_init(const char* path);
void anisette_free(char* p);

void* anisette_session_new_deferred(void);
char* anisette_session_initial(void* h);
char* anisette_session_step(void* h, const unsigned char* body, size_t len);
int anisette_session_closed(void* h);
void anisette_session_free(void* h);
*/
import "C"

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"qqtjs/internal/monitor"
	"qqtjs/internal/nativepool"
	"qqtjs/internal/profiling"
	"sync"
	"unsafe"
)

var (
	adiBinary                 = flag.String("adi-binary", envOr("QQTJS_ADI_BINARY", ""), "path to the Apple ADI binary (e.g. CoreADI-26.x86_64)")
	nativeOnce                sync.Once
	nativeErr                 error
	nativeProfileCapabilities = uint32(C.anisette_profile_capabilities_v2())
)

func engineInit() error {
	nativeOnce.Do(func() {
		if nativeProfileCapabilities&0xff != 2 {
			nativeErr = errors.New("native profiling ABI mismatch; rebuild matching archive")
			return
		}
		path := *adiBinary
		if path == "" {
			for _, c := range []string{"CoreADI-26.x86_64", "assets/CoreADI-26.x86_64", "bin/CoreADI-26.x86_64"} {
				if _, err := os.Stat(c); err == nil {
					path = c
					break
				}
			}
		}
		if path == "" {
			nativeErr = errors.New("adi binary path not set (-adi-binary or QQTJS_ADI_BINARY)")
			return
		}
		cp := C.CString(path)
		defer C.free(unsafe.Pointer(cp))
		if rc := C.anisette_init(cp); rc != 0 {
			nativeErr = fmt.Errorf("anisette_init failed: %d", int(rc))
		}
	})
	return nativeErr
}

func engineClientInfo() ([]byte, error) {
	if err := engineInit(); err != nil {
		return nil, err
	}
	p := C.anisette_client_info()
	if p == nil {
		return nil, errors.New("client_info failed")
	}
	defer C.anisette_free(p)
	return []byte(C.GoString(p)), nil
}

func engineHeaders(raw []byte) ([]byte, error) {
	if err := engineInit(); err != nil {
		return nil, err
	}
	return nativeHeaders(raw)
}

// Caller initializes the engine first; isolated invalid-input ABI tests need no binary.
func nativeHeaders(raw []byte) ([]byte, error) {
	var ptr *C.uchar
	if len(raw) > 0 {
		ptr = (*C.uchar)(unsafe.Pointer(&raw[0]))
	}
	p := C.anisette_headers(ptr, C.size_t(len(raw)))
	if p == nil {
		return nil, errors.New("headers failed")
	}
	defer C.anisette_free(p)
	return []byte(C.GoString(p)), nil
}

type nativeSession struct{ h unsafe.Pointer }

func engineOpen() (engineSession, error) {
	if err := engineInit(); err != nil {
		return nil, err
	}
	h := C.anisette_session_new_deferred()
	if h == nil {
		return nil, errors.New("session create failed")
	}
	return &nativeSession{h: h}, nil
}

func (s *nativeSession) Initial() []byte {
	p := C.anisette_session_initial(s.h)
	if p == nil {
		return nil
	}
	defer C.anisette_free(p)
	return []byte(C.GoString(p))
}

func (s *nativeSession) Step(raw []byte) ([]byte, bool) {
	var ptr *C.uchar
	if len(raw) > 0 {
		ptr = (*C.uchar)(unsafe.Pointer(&raw[0]))
	}
	p := C.anisette_session_step(s.h, ptr, C.size_t(len(raw)))
	if p == nil {
		return nil, true
	}
	defer C.anisette_free(p)
	closed := C.anisette_session_closed(s.h) != 0
	return []byte(C.GoString(p)), closed
}

func (s *nativeSession) Close() {
	if s.h != nil {
		C.anisette_session_free(s.h)
		s.h = nil
	}
}

func engineHeadersProfiled(raw []byte) ([]byte, *profiling.Trace, error) {
	if err := engineInit(); err != nil {
		return nil, nil, err
	}
	return nativeHeadersProfiled(raw)
}
func nativeHeadersProfiled(raw []byte) ([]byte, *profiling.Trace, error) {
	var ptr *C.uchar
	if len(raw) > 0 {
		ptr = (*C.uchar)(unsafe.Pointer(&raw[0]))
	}
	var ns [profiling.HostCPUWords]C.uint64_t
	wordCount := nativeProfileWordCount()
	p := C.anisette_headers_profiled(ptr, C.size_t(len(raw)), &ns[0], C.size_t(wordCount))
	if p == nil {
		return nil, nil, errors.New("headers failed")
	}
	defer C.anisette_free(p)
	tr, err := decodeNativeTrace(ns[:wordCount])
	if err != nil {
		return nil, nil, err
	}
	return []byte(C.GoString(p)), tr, nil
}
func (s *nativeSession) StepProfiled(raw []byte) ([]byte, bool, nativepool.Timing) {
	var ptr *C.uchar
	if len(raw) > 0 {
		ptr = (*C.uchar)(unsafe.Pointer(&raw[0]))
	}
	var ns [profiling.HostCPUWords]C.uint64_t
	wordCount := nativeProfileWordCount()
	var p *C.char
	var closed bool
	t := monitor.TimeCompute(func() {
		p = C.anisette_session_step_profiled(s.h, ptr, C.size_t(len(raw)), &ns[0], C.size_t(wordCount))
		closed = C.anisette_session_closed(s.h) != 0
	})
	tr, err := decodeNativeTrace(ns[:wordCount])
	if err != nil {
		if p != nil {
			C.anisette_free(p)
		}
		return nil, true, nativepool.Timing{CPUNS: -1}
	}

	timing := nativepool.Timing{WallNS: int64(t.Wall), CPUNS: int64(t.CPU), Trace: tr}
	if p == nil {
		return nil, true, timing
	}
	defer C.anisette_free(p)
	return []byte(C.GoString(p)), closed, timing
}

func nativeProfileWordCount() int {
	if nativeProfileCapabilities&0x400 != 0 {
		return profiling.HostCPUWords
	}
	return profiling.Count + 1
}
func decodeNativeTrace(ns []C.uint64_t) (*profiling.Trace, error) {
	words := make([]uint64, len(ns))
	for i, n := range ns {
		words[i] = uint64(n)
	}
	return profiling.DecodeWords(words)
}

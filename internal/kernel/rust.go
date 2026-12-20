//go:build rustkernel && cgo

package kernel

/*
#cgo LDFLAGS: -L${SRCDIR}/../../bin -lreceptionkernel
#include <stdint.h>
uint64_t work_block(uint32_t x, uint32_t y, uint32_t start, uint32_t end);
*/
import "C"
import "context"

const Name = "rust"

func Run(ctx context.Context, a, b int32, n int) (int64, bool) {
	const m int64 = 1000000007
	x, y := uint32((int64(a)%m+m)%m), uint32((int64(b)%m+m)%m)
	for i := 0; i < n; i += 32768 {
		if ctx.Err() != nil {
			return 0, false
		}
		v := uint64(C.work_block(C.uint32_t(x), C.uint32_t(y), C.uint32_t(i), C.uint32_t(min(n, i+32768))))
		x, y = uint32(v>>32), uint32(v)
	}
	return (int64(x) + int64(y)) % m, true
}

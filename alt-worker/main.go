// Second executable: same wire contract, independent block-based uint64 kernel.
package main

import (
	"context"
	"reception/internal/compute"
)

func blocks(ctx context.Context, a, b int32, n int) (int64, bool) {
	const m = 1000000007
	seed := func(z int32) uint64 { return uint64(int64(z)+3*m) % m }
	state := [2]uint64{seed(a), seed(b)}
	for start := 1; start <= n; start += 512 {
		if ctx.Err() != nil {
			return 0, false
		}
		for k := start; k <= min(n, start+511); k++ {
			state[0] = (state[1] + 1013904223 + state[0]*1664525) % m
			state[1] = (state[0] + uint64(k) + state[1]*22695477) % m
		}
	}
	return int64((state[1] + state[0]) % m), true
}
func main() { compute.Serve("blocks", blocks) }

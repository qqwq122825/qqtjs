//go:build !rustkernel

package kernel

import "context"

const Name = "reference"

// Coupled integer recurrence with an exact, language-independent result.
func Run(ctx context.Context, a, b int32, n int) (int64, bool) {
	const m int64 = 1000000007
	x, y := (int64(a)%m+m)%m, (int64(b)%m+m)%m
	for i := 0; i < n; i++ {
		if i%4096 == 0 && ctx.Err() != nil {
			return 0, false
		}
		x = (1664525*x + y + 1013904223) % m
		y = (22695477*y + x + int64(i) + 1) % m
	}
	return (x + y) % m, true
}

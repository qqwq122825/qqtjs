package main

import (
	"context"
	"testing"
)

func TestBlocks(t *testing.T) {
	for _, v := range []struct {
		a, b int32
		n    int
		want int64
	}{
		{7, 11, 1, 300762052}, {7, 11, 2048, 805657383}, {-2147483648, 2147483647, 2048, 745347200},
	} {
		got, ok := blocks(context.Background(), v.a, v.b, v.n)
		if !ok || got != v.want {
			t.Fatal(v, got)
		}
	}
}

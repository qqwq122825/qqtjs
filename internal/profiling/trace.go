// Package profiling carries fixed, payload-free native duration metadata.
package profiling

import (
	"context"
	"time"
)

// ABI order must match adi-macos::profile. Wall durations may nest; do not sum
// them or interpret wall-minus-thread-CPU as a specific lock wait.
const Count = 16

var names = [Count]string{"json_decode", "input_decode", "state_decode", "state_files", "vm_create", "vm_boot", "header_routing", "header_operation", "header_encode", "ffi_encode", "ws_start", "ws_finish", "ws_routing", "ws_set_routing", "state_export", "native_total"}

type Trace struct {
	Mode uint8         `json:"block_metadata_mode,omitempty"`
	NS   [Count]uint64 `json:"ns"`
}

func (t *Trace) Valid() bool {
	if t == nil {
		return true
	}
	if t.Mode > 2 {
		return false
	}
	for _, n := range t.NS {
		if n > uint64(time.Hour) {
			return false
		}
	}
	return true
}
func (t *Trace) Milliseconds() map[string]float64 {
	if t == nil {
		return nil
	}
	m := make(map[string]float64, Count)
	for i, n := range t.NS {
		m[names[i]] = float64(n) / float64(time.Millisecond)
	}
	return m
}

type key struct{}

func WithTrace(ctx context.Context) context.Context { return context.WithValue(ctx, key{}, true) }
func Enabled(ctx context.Context) bool              { v, _ := ctx.Value(key{}).(bool); return v }

func (t *Trace) Accounting() string {
	if t == nil {
		return ""
	}
	switch t.Mode {
	case 1:
		return "query"
	case 2:
		return "packed-v1"
	}
	return ""
}

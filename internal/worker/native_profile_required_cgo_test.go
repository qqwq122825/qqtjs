//go:build cgo && !mockworker

package worker

import (
	"os"
	"testing"
)

// The explicit source-profile recipe must not silently lose paired CPU clocks.
func TestNativeRequiredSourceProfile(t *testing.T) {
	if os.Getenv("QQTJS_REQUIRE_STAGE_HOST_CPU") != "1" {
		t.Skip("strict source-profile ABI gate is opt-in")
	}
	if nativeProfileCapabilities != 0x702 {
		t.Fatalf("required native source profile: capability=%#x, want 0x702 (paired stage CPU)", nativeProfileCapabilities)
	}
	t.Logf("required native source profile capability=%#x", nativeProfileCapabilities)
}

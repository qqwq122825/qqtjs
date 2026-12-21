//go:build cgo && !mockworker

package worker

import (
	"encoding/json"
	"os"
	"qqtjs/internal/profiling"
	"runtime"
	"testing"
)

func TestNativeProfiledErrorProtocol(t *testing.T) {
	normal, e := nativeHeaders([]byte("invalid-private-json"))
	if e != nil {
		t.Fatal(e)
	}
	traced, tr, e := nativeHeadersProfiled([]byte("invalid-private-json"))
	if e != nil {
		t.Fatal(e)
	}
	if string(normal) != string(traced) || tr == nil || tr.NS[0] == 0 || tr.NS[15] < tr.NS[0] {
		t.Fatal("profile changed error protocol or missing trace")
	}
	var v struct{ Result string }
	if json.Unmarshal(traced, &v) != nil || v.Result != "GetHeadersError" {
		t.Fatal("error protocol")
	}
	t.Log("real rebuilt C ABI, invalid input only;response unchanged;numeric decode span;no business-success benchmark")
}

func TestNativeStageCPUCapabilityAndActualBuffer(t *testing.T) {
	on := nativeProfileCapabilities&0x400 != 0
	if want := os.Getenv("QQTJS_TEST_HOST_CPU"); want != "" && (want == "1") != on {
		t.Fatal("wrong archive capability", nativeProfileCapabilities)
	}
	_, tr, err := nativeHeadersProfiled([]byte("synthetic-invalid-json"))
	if err != nil || tr == nil {
		t.Fatal(err)
	}
	if on {
		if nativeProfileWordCount() != profiling.HostCPUWords || tr.CPU == nil {
			t.Fatal("CPU buffer missing")
		}
		if runtime.GOOS == "linux" {
			if _, ok := tr.CPUMilliseconds()["json_decode"]; !ok {
				t.Fatal("Linux threadclock invalid")
			}
		}
	} else if nativeProfileWordCount() != profiling.Count+1 || tr.CPU != nil {
		t.Fatal("legacy buffer changed")
	}
	t.Logf("native capability=%#x words=%d pairedCPU=%v", nativeProfileCapabilities, nativeProfileWordCount(), on)
}

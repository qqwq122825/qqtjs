//go:build cgo && !mockworker

package worker

import (
	"encoding/json"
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

package diagnostic

import (
	"encoding/json"
	"os"
	"path/filepath"
	"qqtjs/internal/profiling"
	"strings"
	"testing"
	"time"
)

func TestNativeMetadataOnlyTrace(t *testing.T) {
	r, e := NewMetadata(privateTemp(t), time.Minute)
	if e != nil {
		t.Fatal(e)
	}
	tr := &profiling.Trace{}
	tr.NS[4] = 500000
	tr.NS[15] = 1000000
	body := []byte(`{"identifier":"PRIVATE-ID","adi_pb":"PRIVATE-STATE","bid":"PRIVATE-BID","adb":"PRIVATE-ADB"}`)
	traces := 0
	for i := 0; i < 100; i++ {
		selected := r.RequestTrace()
		if selected {
			traces++
		}
		row := Row{Protocol: "POST", Status: 200, Profiled: selected}
		if i%2 == 1 {
			row.Protocol = "WS"
		}
		if selected {
			row.NativeStages = tr.Milliseconds()
		}
		r.Record(row, body, []byte(`{"result":"ProvisioningSuccess","adi_pb":"PRIVATE-OUTPUT"}`))
	}
	r.Close()
	if traces != 10 || r.RequestTrace() {
		t.Fatal("sampling/expiry", traces)
	}
	if _, e := os.Stat(filepath.Join(r.Dir, "request.json")); !os.IsNotExist(e) {
		t.Fatal("metadata-only saved request", e)
	}
	b, e := os.ReadFile(filepath.Join(r.Dir, "timings.jsonl"))
	if e != nil {
		t.Fatal(e)
	}
	if strings.Contains(string(b), "PRIVATE-") {
		t.Fatal("input or output leaked")
	}
	got := 0
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var row Row
		if json.Unmarshal([]byte(line), &row) != nil {
			t.Fatal("invalid JSON")
		}
		if row.Profiled {
			got++
			if row.NativeStages["vm_create"] != 0.5 || row.NativeStages["native_total"] != 1 {
				t.Fatal(row)
			}
		}
	}
	if got != 10 {
		t.Fatal("traces dropped", got)
	}
	b, _ = os.ReadFile(filepath.Join(r.Dir, "summary.json"))
	var summary map[string]any
	json.Unmarshal(b, &summary)
	if summary["observed_posts"] != float64(50) || summary["observed_ws_steps"] != float64(50) || summary["capture_request"] != false {
		t.Fatal(summary)
	}
	for _, n := range []string{"timings.jsonl", "summary.json"} {
		st, e := os.Stat(filepath.Join(r.Dir, n))
		if e != nil || st.Mode().Perm() != 0600 {
			t.Fatal(n, e)
		}
	}
	t.Log("POST+WS metadata only;10 native traces/100 operations;no bid/adb/input/header values;mode0600;off after close")
}
func TestNativeTraceExpiryAndCap(t *testing.T) {
	r, e := NewMetadata(privateTemp(t), 20*time.Millisecond)
	if e != nil {
		t.Fatal(e)
	}
	<-r.done
	if r.RequestTrace() {
		t.Fatal("expired trace selected")
	}
	r.Close()
	r, e = NewMetadata(privateTemp(t), time.Minute)
	if e != nil {
		t.Fatal(e)
	}
	n := 0
	for i := 0; i < MaxRows*Every+100; i++ {
		if r.RequestTrace() {
			n++
		}
	}
	r.Close()
	if n != MaxRows {
		t.Fatal("trace sampling unbounded", n)
	}
}

package transport

import (
	"context"
	"encoding/json"
	"github.com/gorilla/websocket"
	"net/http/httptest"
	"os"
	"path/filepath"
	"qqtjs/internal/diagnostic"
	"qqtjs/internal/monitor"
	"qqtjs/internal/profiling"
	"strings"
	"testing"
	"time"
)

type nativeTraceFixture struct{}

func (nativeTraceFixture) HTTP(ctx context.Context, _ string, _ []byte) Reply {
	tr := &profiling.Trace{}
	tr.NS[7] = 1000000
	tr.CPU = &profiling.ThreadCPU{ValidMask: 1 << 7}
	tr.CPU.NS[7] = 500000
	tr.Mode = 2
	c := monitor.ComputeTime{Wall: 2 * time.Millisecond, ChildWall: time.Millisecond, CPU: time.Millisecond}
	if profiling.Enabled(ctx) {
		c.Trace = tr
	}
	return Reply{Status: 200, Body: []byte(`{"result":"Headers","secret":"PRIVATE-HEADER"}`), Compute: c}
}
func (nativeTraceFixture) Open(context.Context) (Session, int) {
	n := 0
	return &Dialogue{Hello: []byte(`{"result":"GiveIdentifier"}`), Next: func(ctx context.Context, _ []byte) Reply {
		n++
		tr := &profiling.Trace{}
		tr.NS[10] = 1000000
		tr.CPU = &profiling.ThreadCPU{ValidMask: 1 << 10}
		tr.CPU.NS[10] = 250000
		tr.Mode = 1
		c := monitor.ComputeTime{Wall: 2 * time.Millisecond, ChildWall: time.Millisecond, CPU: time.Millisecond}
		if profiling.Enabled(ctx) {
			c.Trace = tr
		}
		return Reply{Status: 200, Body: []byte(`{"result":"ProvisioningSuccess","adi_pb":"PRIVATE-STATE"}`), End: n == 2, Compute: c}
	}}, 0
}
func TestNativeTracePostAndWSProtocol(t *testing.T) {
	dir := t.TempDir()
	os.Chmod(dir, 0700)
	r, e := diagnostic.NewMetadata(dir, time.Minute)
	if e != nil {
		t.Fatal(e)
	}
	s := New(Config{Slots: 2, Sessions: 10, Body: 4096, Message: 4096, Timeout: time.Second, Idle: time.Second, Lifetime: time.Minute}, nativeTraceFixture{})
	s.Debug = r
	w := httptest.NewRecorder()
	s.Mux().ServeHTTP(w, httptest.NewRequest("POST", "/v3/get_headers", strings.NewReader(`{"bid":"PRIVATE-BID","adb":"PRIVATE-ADB"}`)))
	if w.Code != 200 || !strings.Contains(w.Body.String(), "PRIVATE-HEADER") {
		t.Fatal("HTTP protocol changed")
	}
	// Advance sampler so the first WS step is selected as well.
	for i := 0; i < 9; i++ {
		r.RequestTrace()
	}
	srv := httptest.NewServer(s.Mux())
	defer srv.Close()
	c, _, e := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/v3/provisioning_session", nil)
	if e != nil {
		t.Fatal(e)
	}
	c.SetReadDeadline(time.Now().Add(time.Second))
	_, hello, e := c.ReadMessage()
	if e != nil || !strings.Contains(string(hello), "GiveIdentifier") {
		t.Fatal(e)
	}
	for i := 0; i < 2; i++ {
		if e = c.WriteMessage(websocket.TextMessage, []byte("PRIVATE-WS-INPUT")); e != nil {
			t.Fatal(e)
		}
		_, b, e := c.ReadMessage()
		if e != nil || !strings.Contains(string(b), "PRIVATE-STATE") {
			t.Fatal(e)
		}
	}
	// Terminal close is after metadata recording, so wait for it before flushing.
	c.ReadMessage()
	c.Close()
	r.Close()
	b, e := os.ReadFile(filepath.Join(r.Dir, "timings.jsonl"))
	if e != nil {
		t.Fatal(e)
	}
	if strings.Contains(string(b), "PRIVATE-") {
		t.Fatal("payload leaked")
	}
	post, ws := false, false
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var row diagnostic.Row
		if json.Unmarshal([]byte(line), &row) != nil {
			t.Fatal("JSON")
		}
		if row.Profiled && row.Protocol == "POST" && row.NativeStages["header_operation"] == 1 && row.NativeStageCPU["header_operation"] == .5 && row.NativeAccounting == "packed-v1" {
			post = true
		}
		if row.Profiled && row.Protocol == "WS" && row.NativeStages["ws_start"] == 1 && row.NativeStageCPU["ws_start"] == .25 && row.NativeAccounting == "query" && row.Result == "ProvisioningSuccess" {
			ws = true
		}
	}
	if !post || !ws {
		t.Fatalf("POST=%v WS=%v metadata=%s", post, ws, b)
	}
	if _, e = os.Stat(filepath.Join(r.Dir, "request.json")); !os.IsNotExist(e) {
		t.Fatal("request saved")
	}
	t.Log("synthetic POST+WS protocol unchanged;per-call native context+stages;no request/response values on disk")
}

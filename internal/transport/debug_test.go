package transport

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"qqtjs/internal/diagnostic"
	"strings"
	"testing"
	"time"
)

func TestDebugPostTimingAndProtocolUnchanged(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	r, err := diagnostic.New(dir, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	s := New(Config{Slots: 1, Body: 1024, Timeout: time.Second, QueueWait: time.Second}, timedFixture{200})
	s.Debug = r
	if !s.Meter.Slots.Take() {
		t.Fatal("take")
	}
	time.AfterFunc(40*time.Millisecond, s.Meter.Slots.Release)
	w := httptest.NewRecorder()
	s.Mux().ServeHTTP(w, httptest.NewRequest("POST", "/v3/get_headers", strings.NewReader(`{"identifier":"sample","adi_pb":"AQ==","password":"secret"}`)))
	r.Close()
	if w.Code != 200 || w.Body.String() != "fixture" {
		t.Fatal("protocol changed")
	}
	b, err := os.ReadFile(filepath.Join(r.Dir, "timings.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var row diagnostic.Row
	if json.Unmarshal(b, &row) != nil || row.Queue < 25 || row.Backend < 7 || row.Wall < 7 || row.Total < row.Queue+row.Backend {
		t.Fatal(row)
	}
	t.Log("same HTTP200 fixture;independent same-request queue/read/backend/native/threadCPU/total captured")
}

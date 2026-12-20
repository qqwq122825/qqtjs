package panel

import (
	"net/http/httptest"
	"path/filepath"
	"qqtjs/internal/monitor"
	"qqtjs/internal/transport"
	"strings"
	"testing"
	"time"
)

func TestManualCapacityOverrides(t *testing.T) {
	cfg := sizingConfig()
	p := filepath.Join(t.TempDir(), "limits.json")
	c := &capacity{app: transport.New(cfg, nil), path: p}
	r := httptest.NewRequest("POST", "/api/limits", strings.NewReader(`{"slots":256,"queue_wait_seconds":120,"sessions":12000,"ws_vms":12000}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Panel-Action", "save-limits")
	w := httptest.NewRecorder()
	c.handle(w, r)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	c = &capacity{app: transport.New(cfg, nil), path: p, readHardware: func() (monitor.Capacity, error) {
		t.Fatal("manual reload consulted hardware")
		return monitor.Capacity{}, nil
	}}
	if err := c.load(); err != nil {
		t.Fatal(err)
	}
	l := c.app.Meter.Limits()
	if !l.ManualCapacity || l.Slots != 256 || l.Sessions != 12000 || l.WSVMs != 12000 || l.QueueWait != 120*time.Second {
		t.Fatal(l)
	}
	for i := 0; i < 12000; i++ {
		if !c.app.Meter.BeginWS() {
			t.Fatal("hidden VM limit", i)
		}
		c.app.Meter.Started(time.Millisecond, false)
	}
	if c.app.Meter.BeginWS() {
		t.Fatal("configured VM ceiling ignored")
	}
	for i := 0; i < 256; i++ {
		if !c.app.Meter.Slots.Take() {
			t.Fatal("hidden slot ceiling", i)
		}
	}
	if c.app.Meter.Slots.Take() {
		t.Fatal("configured slots ignored")
	}
	for i := 0; i < 256; i++ {
		c.app.Meter.Slots.Release()
	}
	for i := 0; i < 12000; i++ {
		if !c.app.Meter.Sessions.Take() {
			t.Fatal("hidden session ceiling", i)
		}
	}
	if c.app.Meter.Sessions.Take() {
		t.Fatal("configured sessions ignored")
	}
	for i := 0; i < 12000; i++ {
		c.app.Meter.Sessions.Release()
	}
	for i := 0; i < 12000; i++ {
		c.app.Meter.EndWS()
	}
	c.update(limitValues{}, true, nil)
	if c.app.Meter.Limits() != cfg.Limits() {
		t.Fatal("reset did not restore defaults")
	}
}

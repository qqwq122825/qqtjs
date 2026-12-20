package panel

import (
	"bytes"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"qqtjs/internal/monitor"
	"qqtjs/internal/transport"
	"strings"
	"testing"
	"time"
)

func sizingConfig() transport.Config {
	return transport.Config{Slots: 2, WSVMs: 1, Sessions: 512, Memory: 1024, Connections: 4096, Body: 16384, Message: 65536,
		Timeout: 5 * time.Second, Idle: 30 * time.Second, Lifetime: 5 * time.Minute, QueueWait: time.Second}
}

func TestAutoSizingProfiles(t *testing.T) {
	c := sizingConfig()
	for _, x := range []struct{ cores, mem, free, wantSlots, ws, sessions, b int }{
		{4, 4096, 3500, 4, 32, 64, 1536},
		{32, 98304, 95000, 32, 1504, 3008, 65536},
		{32, 98304, 4096, 32, 40, 80, 3072},
		{32, 2048, 1900, 8, 1, 64, 384},
	} {
		h := monitor.Capacity{Cores: x.cores, Logical: x.cores, Memory: x.mem, Available: x.free, FileLimit: 65536, RSS: 24}
		v, hw, err := planCapacity(c, h, nil)
		if err != nil {
			t.Fatal(err)
		}
		if v.Slots != x.wantSlots || *v.WSVMs != x.ws || v.Sessions != x.sessions || v.Auto.Budget.Total != x.b || !hw.Estimated {
			t.Fatal(x, v, *v.WSVMs, v.Auto.Budget)
		}
		if err := v.resolve(c).Validate(false); err != nil {
			t.Fatal(err)
		}
		t.Logf("fixture %dc / %dMiB, free=%d: budget=%d slots=%d sessions=%d vms=%d", x.cores, x.mem, x.free, x.b, v.Slots, v.Sessions, *v.WSVMs)
	}
	h := monitor.Capacity{Cores: 32, Memory: 98304, Available: 92500, FileLimit: 204, RSS: 23, Sample: monitor.Costs{WS: 40, Post: 16}}
	c.VM = monitor.VMBudget{Total: 8192, WS: 48, Post: 32}
	v, hw, err := planCapacity(c, h, nil)
	if err != nil || hw.Estimated || v.Auto.Budget.Total != 8192 || v.Auto.Budget.WS != 60 || v.Auto.Budget.Post != 32 || v.Sessions > 92 {
		t.Fatal(v, hw, err)
	}
	h.Available = 10
	if _, _, err := planCapacity(c, h, nil); err == nil {
		t.Fatal("no headroom")
	}
}

func TestAutoActionAndRestore(t *testing.T) {
	p := filepath.Join(t.TempDir(), "limits.json")
	cfg := sizingConfig()
	h := monitor.Capacity{Cores: 32, Logical: 32, Memory: 98304, Available: 90000, FileLimit: 65536, RSS: 30}
	var probeErr error
	makeCap := func() *capacity {
		return &capacity{app: transport.New(cfg, nil), path: p, readHardware: func() (monitor.Capacity, error) { return h, probeErr }}
	}
	c := makeCap()
	call := func(action, body string, want int) string {
		t.Helper()
		r := httptest.NewRequest("POST", "/api/limits", strings.NewReader(body))
		r.Header.Set("X-Panel-Action", action)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		c.handle(w, r)
		if w.Code != want {
			t.Fatalf("got %d, expected %d: %s", w.Code, want, w.Body.String())
		}
		return w.Body.String()
	}
	call("auto-limits", `{"cores":100}`, 400)
	call("save-limits", `{"slots":1,"queue_wait_seconds":0,"auto_capacity":{"budget":{"total_mib":9999}}}`, 400)
	r := call("auto-limits", "{}", 200)
	if !strings.Contains(r, `"ws_vms":"server"`) || !strings.Contains(r, `"cores":32`) {
		t.Fatal(r)
	}
	before := c.app.Meter.Limits()
	data, err := os.ReadFile(p)
	info, e := os.Stat(p)
	if err != nil || e != nil || info.Mode().Perm() != 0600 || before.WSVMs != 1504 || before.Sessions != 3008 {
		t.Fatal(before, err, e)
	}
	if !c.app.Meter.BeginWS() {
		t.Fatal("missing live capacity")
	}
	c.app.Meter.Started(time.Millisecond, false)
	probeErr = errors.New("fixture missing")
	call("auto-limits", "{}", 422)
	probeErr = nil
	h.Available = 20
	call("auto-limits", "{}", 422)
	call("save-limits", `{"slots":-1,"queue_wait_seconds":0,"ws_vms":0}`, 400)
	got, _ := os.ReadFile(p)
	if !bytes.Equal(got, data) || before != c.app.Meter.Limits() || c.app.Meter.VMStats().Live != 1 {
		t.Fatal("failed probes altered state")
	}
	c.app.Meter.EndWS()
	h.Cores, h.Memory, h.Available = 4, 4096, 3400
	c = makeCap()
	if err := c.load(); err != nil {
		t.Fatal(err)
	}
	l := c.app.Meter.Limits()
	if l.Slots != 4 || l.WSVMs != 32 || l.VM.Total != 1536 || c.warning == "" {
		t.Fatal(l)
	}
	call("auto-limits", "{}", 200)
	call("save-limits", `{"slots":2,"queue_wait_seconds":1,"ws_vms":5}`, 200)
	c = makeCap()
	if err := c.load(); err != nil || c.app.Meter.Limits().WSVMs != 5 || c.sources.Slots != "panel" {
		t.Fatal("manual after auto", err)
	}
	call("reset-limits", "{}", 200)
	if c.app.Meter.Limits() != cfg.Limits() || c.hardware != nil {
		t.Fatal("reset failed")
	}
	if err := os.Mkdir(p, 0700); err != nil {
		t.Fatal(err)
	}
	call("auto-limits", "{}", 500)
	if c.app.Meter.Limits() != cfg.Limits() || c.hardware != nil {
		t.Fatal("failed persistence updated state")
	}
	t.Log("forged config refused; detection/write failures preserved state; 32c to 4c reduced budget; manual and reset OK")
}

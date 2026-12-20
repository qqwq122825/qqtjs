package panel

import (
	"context"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"qqtjs/internal/monitor"
	"qqtjs/internal/transport"
)

func testPanel(t *testing.T, calibrated ...bool) (*transport.Server, func(string, string, bool, int) string) {
	t.Helper()
	flags := flag.NewFlagSet("limits", flag.ContinueOnError)
	c := transport.Config{Slots: 4, Sessions: 512, Connections: 1024, Body: 16384, Message: 65536, Memory: 128,
		Timeout: time.Second, Idle: time.Minute, Lifetime: time.Minute, QueueWait: 3 * time.Second}
	if len(calibrated) > 0 {
		c.WSVMs = 1
		c.VM = monitor.VMBudget{Total: 1536, WS: 32, Post: 32}
	}
	flags.IntVar(&c.Slots, "slots", 4, "")
	if err := flags.Parse([]string{"-slots=2"}); err != nil {
		t.Fatal(err)
	}
	s := transport.New(c, nil)
	ui := New()
	mux := s.Mux(ui.Protect)
	ui.Register(mux)
	ui.RegisterLimits(mux, s, flags)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	s.Meter.Start(ctx, nil)
	return s, func(action, body string, login bool, want int) string {
		t.Helper()
		method, path := "POST", "/api/limits"
		if strings.HasPrefix(action, "/") {
			method, path = "GET", action
		}
		r := httptest.NewRequest(method, "http://127.0.0.1"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Panel-Action", action)
		if login {
			r.AddCookie(&http.Cookie{Name: cookie, Value: ui.issue(time.Now())})
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: got %d %s, want %d", method, path, w.Code, w.Body.String(), want)
		}
		return w.Body.String()
	}
}

func TestCapacitySettings(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PANEL_STATE_DIR", dir)
	t.Setenv("PANEL_PASSWORD", "private-test-only")
	path := filepath.Join(dir, "limits.json")
	s, call := testPanel(t)
	const valid = `{"slots":1,"queue_wait_seconds":0,"sessions":1}`
	for _, action := range []string{"/api/limits", "save-limits", "reset-limits"} {
		call(action, valid, false, 401)
	}
	call("no-action", valid, true, 403)
	call("save-limits", strings.Repeat(" ", maxLimitsBytes+1), true, 413)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("unexpected write")
	}
	if !s.Meter.Slots.Take() || !s.Meter.Slots.Take() || !s.Meter.Sessions.Take() {
		t.Fatal("initial limits")
	}
	call("save-limits", valid, true, 200)
	if s.Meter.Slots.Used() != 2 || s.Meter.Slots.Take() || s.Meter.Sessions.Take() {
		t.Fatal("resize changed running work or accepted too many")
	}
	s.Meter.Slots.Release()
	if s.Meter.Slots.Take() {
		t.Fatal("still at the new ceiling")
	}
	s.Meter.Slots.Release()
	s.Meter.Sessions.Release()
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("file is not private", err)
	}
	check := func(input string, fields ...string) {
		t.Helper()
		for _, f := range fields {
			if !strings.Contains(input, f) {
				t.Fatalf("missing %q in %s", f, input)
			}
		}
	}
	check(call("/api/stats", "", true, 200), `"limit":1,`, `"queue_wait_seconds":0,`, `"max_sessions":1,`)
	check(call("/metrics", "", true, 200), "service_limit 1\n", "service_queue_wait_seconds 0\n", "service_ws_limit 1\n")
	for _, bad := range []string{
		"null", "{}", valid + "{}", strings.Replace(valid, "1", "-1", 1), strings.Replace(valid, "1", "0", 1),
		strings.Replace(valid, "1", "1.5", 1), strings.Replace(valid, "1", "129", 1),
		strings.Replace(valid, ":0", ":-1", 1), strings.Replace(valid, ":0", ":61", 1), strings.Replace(valid, ":0", ":null", 1),
		`{"slots":2,"sessions":1}`, `{"slots":1,"queue_wait_seconds":3,"sessions":0}`,
		`{"slots":1,"queue_wait_seconds":3,"sessions":1025}`,
		`{"slots":128,"queue_wait_seconds":60,"sessions":1024}`, // exceeds half-memory reservation
		`{"slots":1,"queue_wait_seconds":3,"sessions":1,"unknown":2}`,
	} {
		call("save-limits", bad, true, 400)
	}
	if b, e := os.ReadFile(path); e != nil || strings.TrimSpace(string(b)) != valid {
		t.Fatal("invalid write", string(b), e)
	}
	check(call("/api/limits", "", true, 200), `"slots":1,`, `"slots":"panel"`)
	reloaded, again := testPanel(t)
	if reloaded.Meter.Limits() != s.Meter.Limits() {
		t.Fatal("lost saved capacity")
	}
	check(again("reset-limits", "{}", true, 200), `"slots":2,`, `"slots":"flag"`, `"queue_wait_seconds":3,`, `"sessions":512,`)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("not cleared", err)
	}
	check(again("save-limits", `{"slots":3,"queue_wait_seconds":0.25}`, true, 200), `"sessions":512,`, `"sessions":"default"`, `"queue_wait_seconds":0.25,`)
	again("reset-limits", "{}", true, 200)
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	broken, read := testPanel(t)
	check(read("/api/limits", "", true, 200), `"warning"`, `"slots":2,`)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	read("save-limits", valid, true, 500)
	if broken.Meter.Limits() != broken.Config.Limits() {
		t.Fatal("disk failure changed runtime limits")
	}
}

func TestVMPanel(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PANEL_STATE_DIR", dir)
	t.Setenv("PANEL_PASSWORD", "private-test-only")
	s, call := testPanel(t, true)
	const body = `{"slots":4,"queue_wait_seconds":3,"sessions":64,"ws_vms":32}`
	call("save-limits", body, false, 401)
	result := call("save-limits", body, true, 200)
	if !strings.Contains(result, `"ws_vm_budget_limit":44`) || !strings.Contains(result, `"ws_vms":"panel"`) {
		t.Fatal(result)
	}
	file := filepath.Join(dir, "limits.json")
	for _, bad := range []string{"-1", "1025", "null", "0.1", "45", "`bad`"} {
		call("save-limits", strings.Replace(body, ":32", ":"+bad, 1), true, 400)
	}
	msg := call("save-limits", strings.Replace(body, ":4,", ":17,", 1), true, 400)
	if !strings.Contains(msg, "POST") {
		t.Fatal(msg)
	}
	saved, err := os.ReadFile(file)
	if err != nil || strings.TrimSpace(string(saved)) != body {
		t.Fatal(string(saved), err)
	}
	info, err := os.Stat(file)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal(err)
	}
	other, restart := testPanel(t, true)
	if s.Meter.Limits() != other.Meter.Limits() {
		t.Fatal("restart")
	}
	if !other.Meter.BeginWS() {
		t.Fatal("reserve")
	}
	other.Meter.Started(time.Millisecond, false)
	restart("save-limits", strings.Replace(body, ":32", ":0", 1), true, 200)
	if other.Meter.BeginWS() || other.Meter.VMStats().Live != 1 {
		t.Fatal("hot shrink")
	}
	other.Meter.EndWS()
	if !strings.Contains(restart("/api/stats", "", true, 200), `"ws_vms":0`) {
		t.Fatal("stats")
	}
	text := restart("/metrics", "", true, 200)
	if !strings.Contains(text, "service_ws_vm_limit 0\n") || !strings.Contains(text, `service_admission_rejected_total{reason="ws_vms"} 1`) {
		t.Fatal(text)
	}
	restart("reset-limits", "{}", true, 200)
	if other.Meter.Limits().WSVMs != 1 {
		t.Fatal("reset")
	}
	_, legacy := testPanel(t)
	legacy("save-limits", body, true, 400)
	t.Log("401, saved 0600, persisted after restart, cap=44, slots=17 rejected, live shrink to 0, reset, uncalibrated rejection OK")
}

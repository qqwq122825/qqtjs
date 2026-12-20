package panel

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"reception/internal/transport"
)

func TestIPPolicy(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PANEL_STATE_DIR", dir)
	t.Setenv("PANEL_PASSWORD", "test-only")
	ui := New()
	server := transport.New(transport.Config{}, nil)
	server.Permit = ui.Permit
	mux := server.Mux(ui.Protect)
	ui.Register(mux)
	req := func(method, path, body string, login bool) int {
		r := httptest.NewRequest(method, "http://127.0.0.1"+path, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:9000"
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Panel-Action", "save-access")
		if login {
			r.AddCookie(&http.Cookie{Name: cookie, Value: ui.issue(time.Now())})
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w.Code
	}
	const allow = `{"mode":"allowlist","entries":["192.0.2.7","198.51.100.0/24","2001:db8::/32"]}`
	if req("POST", "/api/access", allow, false) != 401 || req("GET", "/api/access", "", false) != 401 {
		t.Fatal("settings must require login")
	}
	if req("POST", "/api/access", allow, true) != 200 {
		t.Fatal("save")
	}
	for _, test := range []struct{ method, path string }{{"POST", "/v3/get_headers"}, {"GET", "/v3/client_info"}, {"GET", "/v3/provisioning_session"}} {
		if req(test.method, test.path, "", false) != 403 {
			t.Fatal(test)
		}
	}
	if server.Meter.Denied.Load() != 3 || server.Meter.Slots.Used() != 0 || req("GET", "/healthz", "", false) != 200 || req("GET", "/api/access", "", true) != 200 {
		t.Fatal("scope")
	}
	reloaded := New()
	for remote, want := range map[string]bool{"192.0.2.7:1": true, "[::ffff:192.0.2.7]:7": true, "[2001:db8::6]:80": true, "198.51.100.252:1": true, "203.0.113.1:1": false, "bad": false} {
		if reloaded.Permit(&http.Request{RemoteAddr: remote}) != want {
			t.Fatal(remote)
		}
	}
	for _, invalid := range []string{`{"mode":"allowlist","entries":[]}`, `{"mode":"unknown","entries":[]}`, `{"mode":"allowlist","entries":["0.0.0.0/0"]}`, `{"mode":"allowlist","entries":["192.0.2.2/24"]}`, `{"mode":"all","entries":["bad"]}`, allow + "{}"} {
		if req("POST", "/api/access", invalid, true) != 400 {
			t.Fatal(invalid)
		}
	}
	if ui.Permit(&http.Request{RemoteAddr: "127.0.0.1:5555"}) {
		t.Fatal("invalid update changed policy")
	}
	if req("POST", "/api/access", `{"mode":"all","entries":[]}`, true) != 200 || !New().Permit(&http.Request{RemoteAddr: "127.0.0.1:9999"}) {
		t.Fatal("restore all")
	}
	if err := os.WriteFile(filepath.Join(dir, "ip-policy.json"), []byte("bad"), 0600); err != nil {
		t.Fatal(err)
	}
	if New().Permit(&http.Request{RemoteAddr: "127.0.0.1:123"}) {
		t.Fatal("corrupt policy must fail closed")
	}
}
func TestFirstStartSecret(t *testing.T) {
	name := filepath.Join(t.TempDir(), "private", "admin")
	a, e := passwordFile(name)
	if e != nil || len(a) < 24 {
		t.Fatal("generation failed")
	}
	b, e := passwordFile(name)
	if e != nil || !bytes.Equal([]byte(a), []byte(b)) {
		t.Fatal("unexpected rotation")
	}
	info, e := os.Stat(name)
	if e != nil || info.Mode().Perm() != 0600 {
		t.Fatal("not private")
	}
}

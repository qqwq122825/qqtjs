package panel

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestPanel(t *testing.T) {
	t.Setenv("PANEL_ALLOW_SHORT_PASSWORD", "")
	const localDefault = "test-only"
	t.Setenv("PANEL_PASSWORD", localDefault)
	a := New()
	mux := http.NewServeMux()
	a.Register(mux)
	mux.HandleFunc("GET /api/stats", a.Protect(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	request := func(method, path, password string, token *http.Cookie, remote string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://127.0.0.1:8090"+path, strings.NewReader(url.Values{"password": {password}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.RemoteAddr = remote
		if token != nil {
			r.AddCookie(token)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	const localAddr = "127.0.0.1:3456"
	w := request("GET", "/panel", "", nil, localAddr)
	if !strings.Contains(w.Body.String(), `name="password"`) || strings.Contains(w.Body.String(), `name="username"`) {
		t.Fatal("login form")
	}
	if request("GET", "/api/stats", "", nil, localAddr).Code != 401 {
		t.Fatal("anonymous")
	}
	if request("GET", "/panel", "", nil, "192.0.2.6:9000").Code != 403 {
		t.Fatal("nonlocal default")
	}
	if request("POST", "/panel/login", "not-it", nil, localAddr).Code != 401 {
		t.Fatal("invalid form")
	}
	auth := request("POST", "/panel/login", localDefault, nil, localAddr)
	if auth.Code != 303 || len(auth.Result().Cookies()) != 1 {
		t.Fatal("login failed")
	}
	cookie := auth.Result().Cookies()[0]
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode {
		t.Fatal("cookie flags")
	}
	html := request("GET", "/panel", "", cookie, localAddr).Body.String()
	for _, id := range []string{"hostCPU", "hostMemory", "cpuLine", "memLine", "triage", "recentEvents", "issueCount", "benchImport", "settingsButton", "settingsDialog", "displayBox", "showPost", "postLast", "postCPU", "postP95", "postRows"} {
		if !strings.Contains(html, `id="`+id+`"`) {
			t.Fatal("missing panel element", id)
		}
	}
	if strings.Contains(html, `id="pressure"`) || strings.Contains(html, `id="decision"`) {
		t.Fatal("the host panel must not render a composite dial or admission advice")
	}
	if request("GET", "/api/stats", "", cookie, localAddr).Code != 200 {
		t.Fatal("access")
	}
	if request("POST", "/panel/logout", "", cookie, localAddr).Result().Cookies()[0].MaxAge >= 0 {
		t.Fatal("cookie not deleted")
	}
	cookie.Value = a.issue(time.Now().Add(-9 * time.Hour))
	if request("GET", "/api/stats", "", cookie, localAddr).Code != 401 {
		t.Fatal("expired")
	}
}

func TestPanelUnconfigured(t *testing.T) {
	t.Setenv("PANEL_PASSWORD_FILE", "")
	t.Setenv("PANEL_PASSWORD", "")
	mux := http.NewServeMux()
	New().Register(mux)
	req := httptest.NewRequest("POST", "http://127.0.0.1/panel/login", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != 503 || len(w.Result().Cookies()) != 0 {
		t.Fatal("empty credentials enabled")
	}
}

func TestShortPasswordOptIn(t *testing.T) {
	t.Setenv("PANEL_STATE_DIR", t.TempDir())
	t.Setenv("PANEL_PASSWORD_FILE", "")
	for _, tt := range []struct {
		pass, flag string
		want       int
	}{
		{"demo06", "", 403}, {"demo06", "true", 403}, {"demo06", "1", 303}, {"tiny", "1", 403}, {"", "1", 503}, {"long-test-password", "", 303},
	} {
		t.Setenv("PANEL_PASSWORD", tt.pass)
		t.Setenv("PANEL_ALLOW_SHORT_PASSWORD", tt.flag)
		a := New()
		mux := http.NewServeMux()
		a.Register(mux)
		r := httptest.NewRequest("POST", "http://service.example/panel/login", strings.NewReader(url.Values{"password": {tt.pass}}.Encode()))
		r.RemoteAddr = "192.0.2.7:8010"
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != tt.want {
			t.Fatalf("flag=%q length=%d got %d, want %d", tt.flag, len(tt.pass), w.Code, tt.want)
		}
	}
}

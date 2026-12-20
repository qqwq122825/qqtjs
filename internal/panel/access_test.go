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
	for _, id := range []string{"pressure", "triage", "recentEvents", "issueCount", "benchImport"} {
		if !strings.Contains(html, `id="`+id+`"`) {
			t.Fatal("missing panel element", id)
		}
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

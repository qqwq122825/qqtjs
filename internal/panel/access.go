package panel

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/base64"
	"encoding/binary"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

//go:embed panel.html
var home []byte

//go:embed login.html
var form []byte

const cookie = "reception_admin"
const life = 8 * time.Hour

type Access struct {
	stateDir  string
	policy    policy
	digest    [32]byte
	key       [32]byte
	localOnly bool
	disabled  bool
}

func New() *Access {
	pass := os.Getenv("PANEL_PASSWORD")
	if path := os.Getenv("PANEL_PASSWORD_FILE"); pass == "" && path != "" {
		var err error
		pass, err = passwordFile(path)
		if err != nil {
			log.Fatal(err)
		}
	}
	if len(pass) > 256 {
		log.Fatal("PANEL_PASSWORD over 256 bytes")
	}
	// Per-process compatibility setting; never relax the password-file policy.
	shortOptIn := os.Getenv("PANEL_ALLOW_SHORT_PASSWORD") == "1" && len(pass) >= 6
	a := &Access{digest: sha256.Sum256([]byte(pass)), localOnly: len(pass) < 12 && !shortOptIn, disabled: pass == ""}
	if _, err := rand.Read(a.key[:]); err != nil {
		log.Fatal(err)
	}
	dir := os.Getenv("PANEL_STATE_DIR")
	if dir == "" {
		dir = ".run"
	}
	a.stateDir = dir
	a.policy.load(filepath.Join(dir, "ip-policy.json"))
	return a
}
func (a *Access) sign(b []byte) []byte {
	m := hmac.New(sha256.New, a.key[:])
	m.Write(b)
	return m.Sum(nil)
}
func (a *Access) issue(now time.Time) string {
	var raw [24]byte
	binary.BigEndian.PutUint64(raw[:8], uint64(now.Add(life).Unix()))
	if _, e := rand.Read(raw[8:]); e != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(append(raw[:], a.sign(raw[:])...))
}
func (a *Access) valid(r *http.Request) bool {
	c, e := r.Cookie(cookie)
	if e != nil || len(c.Value) > 128 {
		return false
	}
	b, e := base64.RawURLEncoding.DecodeString(c.Value)
	return e == nil && len(b) == 56 && hmac.Equal(a.sign(b[:24]), b[24:]) && int64(binary.BigEndian.Uint64(b[:8])) > time.Now().Unix()
}
func local(s string) bool {
	if h, _, e := net.SplitHostPort(s); e == nil {
		s = h
	}
	return strings.EqualFold(s, "localhost") || net.ParseIP(strings.Trim(s, "[]")).IsLoopback()
}
func (a *Access) allowed(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
	if a.disabled {
		http.Error(w, "Panel disabled. Configure PANEL_PASSWORD.", http.StatusServiceUnavailable)
		return false
	}
	if a.localOnly && (!local(r.RemoteAddr) || !local(r.Host) || r.Header.Get("Forwarded") != "" || r.Header.Get("X-Forwarded-For") != "" || r.Header.Get("X-Real-IP") != "") {
		http.Error(w, "Local panel only. Set PANEL_PASSWORD (12+ bytes) for a trusted network.", 403)
		return false
	}
	if r.Method == "POST" {
		origin := r.Header.Get("Origin")
		scheme := "http://"
		if r.TLS != nil {
			scheme = "https://"
		}
		if (origin != "" && origin != scheme+r.Host) || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
			http.Error(w, "origin rejected", 403)
			return false
		}
	}
	return true
}
func (a *Access) Protect(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !a.allowed(w, r) {
			return
		}
		if !a.valid(r) {
			http.Error(w, "login required", 401)
			return
		}
		next(w, r)
	}
}
func (a *Access) Register(m *http.ServeMux) {
	m.HandleFunc("GET /api/access", a.Protect(a.configure))
	m.HandleFunc("POST /api/access", a.Protect(a.configure))
	m.HandleFunc("GET /panel", func(w http.ResponseWriter, r *http.Request) {
		if !a.allowed(w, r) {
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if !a.valid(r) {
			_, _ = w.Write(form)
			return
		}
		_, _ = w.Write(home)
	})
	m.HandleFunc("POST /panel/login", func(w http.ResponseWriter, r *http.Request) {
		if !a.allowed(w, r) {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1024)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", 400)
			return
		}
		digest := sha256.Sum256([]byte(r.PostForm.Get("password")))
		if subtle.ConstantTimeCompare(a.digest[:], digest[:]) != 1 {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(401)
			_, _ = w.Write(form)
			return
		}
		token := a.issue(time.Now())
		if token == "" {
			http.Error(w, "unavailable", 503)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: cookie, Value: token, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: r.TLS != nil, MaxAge: int(life.Seconds())})
		http.Redirect(w, r, "/panel", 303)
	})
	m.HandleFunc("POST /panel/logout", func(w http.ResponseWriter, r *http.Request) {
		if !a.allowed(w, r) {
			return
		}
		http.SetCookie(w, &http.Cookie{Name: cookie, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: r.TLS != nil, MaxAge: -1})
		http.Redirect(w, r, "/panel", 303)
	})
}

package panel

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
)

const maxConfig = 32 << 10

type rules struct {
	Mode    string   `json:"mode"`
	Entries []string `json:"entries"`
}
type compiled struct {
	rules
	exact  map[netip.Addr]struct{}
	ranges []netip.Prefix
}
type policy struct {
	current atomic.Pointer[compiled]
	mu      sync.Mutex
	path    string
}

func parseRules(b []byte) (*compiled, error) {
	var input rules
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if len(b) > maxConfig || dec.Decode(&input) != nil || dec.Decode(new(any)) != io.EOF || (input.Mode != "all" && input.Mode != "allowlist") || input.Entries == nil || len(input.Entries) > 256 {
		return nil, errors.New("请选择访问模式，最多填写 256 条规则")
	}
	c := &compiled{rules: rules{Mode: input.Mode, Entries: []string{}}, exact: make(map[netip.Addr]struct{})}
	for i, v := range input.Entries {
		v = strings.TrimSpace(v)
		if ip, err := netip.ParseAddr(v); err == nil && ip.Zone() == "" {
			ip = ip.Unmap()
			if _, ok := c.exact[ip]; !ok {
				c.exact[ip] = struct{}{}
				c.Entries = append(c.Entries, ip.String())
			}
			continue
		}
		p, err := netip.ParsePrefix(v)
		if err != nil || p.Bits() == 0 || p.Addr().Is4In6() || p != p.Masked() {
			return nil, fmt.Errorf("第 %d 条无效，请填写单个 IP 或规范网段，不支持 /0", i+1)
		}
		c.ranges = append(c.ranges, p)
		c.Entries = append(c.Entries, p.String())
	}
	if c.Mode == "allowlist" && len(c.Entries) == 0 {
		return nil, errors.New("白名单不能为空，请先填写 IP")
	}
	return c, nil
}
func (p *policy) load(path string) {
	p.path = path
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		p.current.Store(&compiled{rules: rules{Mode: "all", Entries: []string{}}})
		return
	}
	var c *compiled
	if err == nil {
		defer f.Close()
		var data []byte
		data, err = io.ReadAll(io.LimitReader(f, maxConfig+1))
		if err == nil {
			c, err = parseRules(data)
		}
	}
	if err != nil {
		log.Printf("IP policy unreadable; blocking business requests until repaired: %v", err)
		c = &compiled{rules: rules{Mode: "blocked", Entries: []string{}}}
	}
	p.current.Store(c)
}
func (p *policy) save(c *compiled) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := saveJSON(p.path, c.rules); err != nil {
		return err
	}
	p.current.Store(c)
	return nil
}

// Write a private file in the same directory, then atomically replace the old one.
func saveJSON(path string, value any) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = json.NewEncoder(f).Encode(value); err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	return err
}
func peer(r *http.Request) netip.Addr {
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return netip.Addr{}
	}
	return ap.Addr().Unmap()
}

// Direct TCP peers only. Never trust forwarding headers from clients.
func (a *Access) Permit(r *http.Request) bool {
	c := a.policy.current.Load()
	if c.Mode == "all" {
		return true
	}
	ip := peer(r)
	if !ip.IsValid() || c.Mode != "allowlist" {
		return false
	}
	if _, ok := c.exact[ip]; ok {
		return true
	}
	for _, p := range c.ranges {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}
func (a *Access) configure(w http.ResponseWriter, r *http.Request) {
	if r.Method == "POST" {
		if r.Header.Get("Content-Type") != "application/json" || r.Header.Get("X-Panel-Action") != "save-access" {
			http.Error(w, "请使用面板保存设置", 403)
			return
		}
		b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxConfig))
		if err != nil {
			http.Error(w, "规则过长", 413)
			return
		}
		c, err := parseRules(b)
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		if err = a.policy.save(c); err != nil {
			log.Printf("saving IP policy: %v", err)
			http.Error(w, "保存失败，请检查配置目录写权限，原规则未改变", 500)
			return
		}
	}
	c := a.policy.current.Load()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		rules
		Peer string `json:"peer"`
	}{c.rules, peer(r).String()})
}

// Optional first-run credential, kept outside the web and source directories.
// Never log its value or return it over HTTP.
func passwordFile(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", errors.New("PANEL_PASSWORD_FILE must be absolute")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return "", err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err == nil {
		var b [24]byte
		if _, err = rand.Read(b[:]); err == nil {
			_, err = fmt.Fprintln(f, base64.RawURLEncoding.EncodeToString(b[:]))
		}
		if e := f.Close(); err == nil {
			err = e
		}
		if err != nil {
			return "", err
		}
	} else if !errors.Is(err, os.ErrExist) {
		return "", err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 258 {
		return "", errors.New("invalid panel password file: use a private regular file (0600)")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	value := strings.TrimSpace(string(b))
	if len(value) < 12 || len(value) > 256 {
		return "", errors.New("invalid panel password length")
	}
	return value, nil
}

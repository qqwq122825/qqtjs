package load

import (
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// Local helper for acceptance scripts: no passwords in URLs, argv or output.
func inspect(addr, which string) {
	paths := map[string]string{"panel": "/panel", "metrics": "/metrics", "stats": "/api/stats"}
	if paths[which] == "" {
		log.Fatal("inspect: panel, metrics or stats")
	}
	pass := os.Getenv("PANEL_PASSWORD")
	if pass == "" {
		log.Fatal("set PANEL_PASSWORD in the environment to inspect the panel")
	}
	c := http.Client{Transport: &http.Transport{}, Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	r, e := c.PostForm(addr+"/panel/login", url.Values{"password": {pass}})
	if e != nil {
		log.Fatal(e)
	}
	r.Body.Close()
	if r.StatusCode != 303 {
		log.Fatal("panel login: ", r.Status)
	}
	req, e := http.NewRequest("GET", addr+paths[which], nil)
	if e != nil {
		log.Fatal(e)
	}
	for _, cookie := range r.Cookies() {
		req.AddCookie(cookie)
	}
	resp, e := c.Do(req)
	if e != nil {
		log.Fatal(e)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		log.Fatal("inspect: ", resp.Status)
	}
	if _, err := io.Copy(os.Stdout, io.LimitReader(resp.Body, 1<<20)); err != nil {
		log.Fatal(err)
	}
}
func localAddress(addr string) error {
	u, e := url.Parse(addr)
	if e != nil || u.Scheme != "http" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.Trim(u.Path, "/") != "" || !net.ParseIP(u.Hostname()).IsLoopback() {
		return fmt.Errorf("bench is restricted to a local HTTP origin, e.g. http://127.0.0.1:8090")
	}
	return nil
}

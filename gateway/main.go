package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"reception/internal/panel"
	"time"

	"github.com/gorilla/websocket"
	"reception/internal/monitor"
	"reception/internal/transport"
)

type proxy struct {
	httpURL, wsURL string
	client, stats  *http.Client
	timeout        time.Duration
	message        int
}

func newProxy(addr string, c transport.Config) *proxy {
	u, e := url.Parse(addr)
	if e != nil || u.Scheme != "http" || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		log.Fatal("-worker requires http://host:port (no path)")
	}
	pool := func(n int) *http.Client {
		idle := n
		if idle == 0 {
			idle = 512
		}
		t := &http.Transport{MaxIdleConns: idle, MaxIdleConnsPerHost: idle, MaxConnsPerHost: n, IdleConnTimeout: c.Idle, DisableCompression: true, MaxResponseHeaderBytes: 8192,
			DialContext: (&net.Dialer{Timeout: c.Timeout, KeepAlive: 30 * time.Second}).DialContext}
		return &http.Client{Transport: t, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	return &proxy{addr, "ws://" + u.Host + "/v3/provisioning_session", pool(c.Slots), pool(1), c.Timeout, c.Message}
}
func problem(err error) transport.Reply {
	var n net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &n) && n.Timeout()) {
		return transport.Fail(504, "worker_timeout")
	}
	return transport.Fail(502, "worker_unavailable")
}

const responseLimit = 64 << 10

func (p *proxy) HTTP(ctx context.Context, method string, raw []byte) transport.Reply {
	path := "/v3/get_headers"
	if method == "GET" {
		path = "/v3/client_info"
	}
	req, err := http.NewRequestWithContext(ctx, method, p.httpURL+path, bytes.NewReader(raw))
	if err != nil {
		return problem(err)
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := p.client.Do(req)
	if err != nil {
		return problem(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, responseLimit+1))
	if err != nil {
		return problem(err)
	}
	if len(b) > responseLimit || res.StatusCode >= 600 || res.StatusCode >= 300 && res.StatusCode < 400 {
		return transport.Fail(502, "worker_response")
	}
	return transport.Reply{Status: res.StatusCode, Body: b}
}
func (p *proxy) Open(ctx context.Context) (transport.Session, int) {
	dial := websocket.Dialer{HandshakeTimeout: p.timeout, ReadBufferSize: 2048, WriteBufferSize: 2048}
	c, r, e := dial.DialContext(ctx, p.wsURL, nil)
	if e != nil {
		if r != nil {
			r.Body.Close()
			if r.StatusCode == 429 {
				return nil, 429
			}
		}
		return nil, problem(e).Status
	}
	c.SetReadLimit(int64(p.message))
	return &relay{c}, 0
}

type relay struct{ c *websocket.Conn }

func (s *relay) Close() { s.c.Close() }
func (p *proxy) fetch(ctx context.Context) *monitor.Node {
	sub, stop := context.WithTimeout(ctx, 350*time.Millisecond)
	defer stop()
	req, err := http.NewRequestWithContext(sub, "GET", p.httpURL+"/api/stats", nil)
	if err != nil {
		return nil
	}
	res, err := p.stats.Do(req)
	if err != nil {
		return nil
	}
	defer res.Body.Close()
	var node monitor.Node
	if res.StatusCode != 200 || json.NewDecoder(io.LimitReader(res.Body, 32768)).Decode(&node) != nil || node.Max < 1 || time.Since(time.Unix(node.At, 0)) > 4*time.Second {
		return nil
	}
	return &node
}
func main() {
	c := transport.Flags(true)
	target := flag.String("worker", "http://127.0.0.1:8081", "Worker base origin")
	flag.Parse()
	if e := c.Validate(true); e != nil {
		log.Fatal(e)
	}
	p := newProxy(*target, *c)
	srv := transport.New(*c, p)
	ui := panel.New()
	srv.Permit = ui.Permit
	mux := srv.Mux(ui.Protect)
	ui.Register(mux)
	srv.Run(mux, p.fetch)
}

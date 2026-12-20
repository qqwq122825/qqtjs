// Open-loop arrivals. No queue or retries; saturated arrivals are counted as dropped.
package load

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"errors"
	"github.com/gorilla/websocket"
	"reception/internal/transport"
)

type driver struct {
	client    *http.Client
	mode, url string
	timeout   time.Duration
	steps     []round
	once      bool
	responses atomic.Int64
}

func (d *driver) call() int {
	if d.mode == "post" {
		s := d.steps[0]
		res, err := d.client.Post(d.url+"/v3/get_headers", "application/json", bytes.NewReader(s.Send))
		if err != nil {
			return 0
		}
		defer res.Body.Close()
		b, e := io.ReadAll(io.LimitReader(res.Body, 65537))
		if e != nil || len(b) > 65536 {
			return 0
		}
		d.responses.Add(1)
		if d.once {
			fmt.Println(string(b))
		}
		if res.StatusCode == 200 && !s.matches(b) {
			return -1
		}
		return res.StatusCode
	}
	deadline := time.Now().Add(d.timeout)
	dial := websocket.Dialer{HandshakeTimeout: d.timeout}
	c, res, err := dial.Dial("ws"+strings.TrimPrefix(d.url, "http")+"/v3/provisioning_session", nil)
	if err != nil {
		if res != nil {
			res.Body.Close()
			return res.StatusCode
		}
		return 0
	}
	defer c.Close()
	c.SetReadLimit(65536)
	for _, s := range d.steps {
		if len(s.Send) > 0 {
			_ = c.SetWriteDeadline(deadline)
			if d.once {
				fmt.Println(">", string(s.Send))
			}
			if c.WriteMessage(websocket.TextMessage, s.Send) != nil {
				return 0
			}
		}
		_ = c.SetReadDeadline(deadline)
		t, b, e := c.ReadMessage()
		if e != nil {
			var ce *websocket.CloseError
			if errors.As(e, &ce) && ce.Code != 1006 && ce.Code != 1000 {
				return transport.CloseStatus(ce.Code)
			}
			return 0
		}
		if len(s.Send) > 0 {
			d.responses.Add(1)
		}
		if d.once {
			fmt.Println("<", string(b))
		}
		if t != websocket.TextMessage || !s.matches(b) {
			return -1
		}
	}
	return 200
}

type metrics struct {
	ok, busy, failed, other, bad, network atomic.Int64
	hist                                  [2048]atomic.Int64 // upper edges in microseconds, 1% resolution
}

func (m *metrics) add(code int, d time.Duration) {
	switch {
	case code == 0:
		m.network.Add(1)
		return
	case code == -1:
		m.bad.Add(1)
	case code == 200:
		m.ok.Add(1)
	case code == 429:
		m.busy.Add(1)
	case code >= 500:
		m.failed.Add(1)
	default:
		m.other.Add(1)
	}
	i := int(math.Ceil(math.Log(float64(max(1, d.Microseconds()))) / math.Log(1.01)))
	m.hist[min(i, len(m.hist)-1)].Add(1)
}
func (m *metrics) quantile(p, n int64) float64 {
	if n == 0 {
		return 0
	}
	var acc int64
	for i := range m.hist {
		acc += m.hist[i].Load()
		if acc*100 >= p*n {
			return math.Ceil(math.Pow(1.01, float64(i))) / 1000
		}
	}
	return 0
}
func round2(n float64) float64 { return math.Round(n*100) / 100 }
func Run() {
	inspectMode := flag.String("inspect", "", "inspect local panel, metrics or stats")
	mode := flag.String("mode", "post", "post or ws")
	addr := flag.String("url", "http://127.0.0.1:8090", "local service origin")
	rate := flag.Int("rate", 100, "scheduled POSTs or WS sessions / second")
	duration := flag.Duration("duration", 10*time.Second, "arrival window (1s..30m)")
	workers := flag.Int("conns", 64, "maximum concurrent transactions")
	timeout := flag.Duration("timeout", 5*time.Second, "total deadline including handshake")
	delay := flag.Int("delay-ms", 0, "injected delay")
	level := flag.String("workload", "small", "small, medium, large")

	file := flag.String("scenario", "", "override with JSON rounds file")
	once := flag.Bool("once", false, "print one verified transaction")
	flag.Parse()
	if err := localAddress(*addr); err != nil {
		log.Fatal(err)
	}
	if *inspectMode != "" {
		inspect(strings.TrimRight(*addr, "/"), *inspectMode)
		return
	}
	if *mode != "post" && *mode != "ws" || *rate < 1 || *rate > 20000 || *duration < time.Second || *duration > 30*time.Minute || *workers < 1 || *workers > 1024 || *timeout < 50*time.Millisecond || *timeout > 30*time.Second || len(*addr) > 256 || !strings.HasPrefix(*addr, "http://") {
		log.Fatal("invalid mode, origin, rate, duration, conns or timeout")
	}
	steps, err := scenario(*file, *mode, *level, *delay)
	if err != nil {
		log.Fatal(err)
	}
	tr := &http.Transport{MaxConnsPerHost: *workers, MaxIdleConns: *workers, MaxIdleConnsPerHost: *workers, IdleConnTimeout: 30 * time.Second,
		DisableCompression: true, MaxResponseHeaderBytes: 8192, DialContext: (&net.Dialer{Timeout: *timeout}).DialContext}
	client := &http.Client{Transport: tr, Timeout: *timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	d := driver{client: client, mode: *mode, url: strings.TrimRight(*addr, "/"), timeout: *timeout, steps: steps, once: *once}
	if *once {
		code := d.call()
		if code != 200 {
			log.Fatalf("transaction failed: %d (0=transport, -1=mismatch)", code)
		}
		return
	}
	var m metrics
	var wg sync.WaitGroup
	active := make(chan struct{}, *workers)
	total := int64(*rate) * int64(*duration) / int64(time.Second)
	var late, ended, full int64
	var peak atomic.Int64
	var current atomic.Int64
	start := time.Now()
	for i := int64(0); i < total; i++ {
		due := start.Add(time.Duration(i * int64(time.Second) / int64(*rate)))
		if wait := time.Until(due); wait > 0 {
			time.Sleep(wait)
		}
		// Do not replay an old backlog after a scheduler pause.
		now := time.Now()
		if !now.Before(start.Add(*duration)) {
			ended++
			continue
		}
		if now.Sub(due) > 5*time.Millisecond {
			late++
			continue
		}
		select {
		case active <- struct{}{}:
			wg.Add(1)
			go func() {
				defer wg.Done()
				activeNow := current.Add(1)
				for old := peak.Load(); activeNow > old; old = peak.Load() {
					if peak.CompareAndSwap(old, activeNow) {
						break
					}
				}
				t := time.Now()
				status := d.call()
				current.Add(-1)
				m.add(status, time.Since(t))
				<-active
			}()
		default:
			full++
		}
	}
	time.Sleep(time.Until(start.Add(*duration)))
	wg.Wait()
	seconds := time.Since(start).Seconds()
	drop := late + ended + full
	n := total - drop - m.network.Load()
	out := map[string]any{"peak_inflight": peak.Load(), "mode": *mode, "rate": *rate, "scheduled": total, "elapsed_s": round2(seconds), "qps": round2(float64(n) / seconds), "success_qps": round2(float64(m.ok.Load()) / seconds),
		"responses_qps": round2(float64(d.responses.Load()) / seconds), "ok": m.ok.Load(), "429": m.busy.Load(), "5xx": m.failed.Load(), "other": m.other.Load(),
		"started": total - drop, "dropped_late": late, "dropped_end": ended, "dropped_full": full,
		"dropped": drop, "transport_errors": m.network.Load(), "mismatch": m.bad.Load(), "p50_ms": m.quantile(50, n), "p95_ms": m.quantile(95, n), "p99_ms": m.quantile(99, n)}
	_ = json.NewEncoder(os.Stdout).Encode(out)
	if m.bad.Load()+m.network.Load()+m.other.Load()+m.failed.Load() > 0 || n == 0 {
		os.Exit(1)
	}
}

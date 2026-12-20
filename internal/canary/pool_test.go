package canary

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"github.com/gorilla/websocket"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A real subprocess exercises startup, routing, WS pinning and teardown. It is
// a transport fixture, not a claim about native compute performance.
func TestWorkerHelper(t *testing.T) {
	idx := -1
	for i, a := range os.Args {
		if a == "--" {
			idx = i
			break
		}
	}
	if idx < 0 {
		return
	}
	fs := flag.NewFlagSet("helper", flag.ExitOnError)
	addr := fs.String("listen", "", "")
	fs.Int("slots", 0, "")
	fs.Int("sessions", 0, "")
	fs.Int("ws-vms", 0, "")
	fs.Int("memory", 0, "")
	fs.String("adi-binary", "", "")
	_ = fs.Parse(os.Args[idx+1:])
	if os.Getenv("PANEL_PASSWORD") != "" || os.Getenv("PANEL_PASSWORD_FILE") != "" {
		os.Exit(9)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "ok") })
	mux.HandleFunc("/v3/client_info", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"client_info":"test-profile","user_agent":"test-agent"}`)
	})
	mux.HandleFunc("/v3/get_headers", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Test-Worker", fmt.Sprint(os.Getpid()))
		b, _ := io.ReadAll(r.Body)
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			w.WriteHeader(500)
			return
		}
		_, _ = w.Write(b)
	})
	mux.HandleFunc("/v3/provisioning_session", func(w http.ResponseWriter, r *http.Request) {
		u := websocket.Upgrader{}
		c, e := u.Upgrade(w, r, nil)
		if e != nil {
			return
		}
		defer c.Close()
		for {
			typ, b, e := c.ReadMessage()
			if e != nil {
				return
			}
			_ = c.WriteMessage(typ, []byte(fmt.Sprintf("%d:%s", os.Getpid(), b)))
		}
	})
	ln, e := net.Listen("tcp", *addr)
	if e != nil {
		os.Exit(3)
	}
	log.Printf("listening on %s slots=1 sessions=1", ln.Addr())
	_ = http.Serve(ln, mux)
	os.Exit(0)
}
func testConfig(t *testing.T) Config {
	t.Helper()
	d := filepath.Join(t.TempDir(), "private")
	if e := os.Mkdir(d, 0700); e != nil {
		t.Fatal(e)
	}
	d, err := filepath.EvalSymlinks(d)
	if err != nil {
		t.Fatal(err)
	}
	return Config{Binary: os.Args[0], Listen: "127.0.0.1:0", StateDir: d, Workers: 2, Slots: 88, Sessions: 3001, VMs: 3000, CPUs: 40, GoMemoryMiB: 1024, Wait: 3 * time.Second, command: func(_ string, args ...string) *exec.Cmd {
		return exec.Command(os.Args[0], append([]string{"-test.run=^TestWorkerHelper$", "--"}, args...)...)
	}}
}
func TestPlanTotals(t *testing.T) {
	for _, n := range []int{1, 4, 8} {
		c := testConfig(t)
		c.Workers = n
		ss, e := c.Plan()
		if e != nil {
			t.Fatal(e)
		}
		sum := Share{}
		for _, s := range ss {
			sum.Slots += s.Slots
			sum.Sessions += s.Sessions
			sum.VMs += s.VMs
			sum.CPUs += s.CPUs
			sum.GoMemoryMiB += s.GoMemoryMiB
		}
		if sum.Slots != 88 || sum.Sessions != 3001 || sum.VMs != 3000 || sum.CPUs != 40 || sum.GoMemoryMiB != 1024 {
			t.Fatal(sum)
		}
	}
	for _, addr := range []string{"0.0.0.0:18080", "localhost:18080", "107.150.36.2:18080", "invalid"} {
		c := testConfig(t)
		c.Listen = addr
		if _, e := c.Plan(); e == nil {
			t.Fatal("non-loopback accepted", addr)
		}
	}
}
func TestRoutingAndCleanup(t *testing.T) {
	t.Setenv("PANEL_PASSWORD", "must-not-leak")
	t.Setenv("PANEL_PASSWORD_FILE", "must-not-leak")
	c := testConfig(t)
	p, e := Start(context.Background(), c)
	if e != nil {
		t.Fatal(e)
	}
	defer p.Close()
	ids := p.PIDs()
	if len(ids) != 2 || ids[0] == ids[1] {
		t.Fatal(ids)
	}
	for i := 0; i < 2; i++ {
		b, e := os.ReadFile(filepath.Join(p.Dir(), fmt.Sprintf("worker-%02d", i+1), "limits.json"))
		if e != nil {
			t.Fatal(e)
		}
		var v struct{ Slots, Sessions int }
		if json.Unmarshal(b, &v) != nil || v.Slots != 44 || v.Sessions < 1500 {
			t.Fatal(string(b))
		}
	}
	srv := httptest.NewServer(p)
	defer srv.Close()
	seen := map[string]bool{}
	for i := 0; i < 6; i++ {
		req, _ := http.NewRequest("POST", srv.URL+"/v3/get_headers", strings.NewReader(`{"test":"opaque"}`))
		req.Header.Set("Authorization", "must-strip")
		req.Header.Set("Cookie", "must-strip")
		res, e := http.DefaultClient.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		b, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != 200 || !bytes.Equal(b, []byte(`{"test":"opaque"}`)) {
			t.Fatal(res.StatusCode, string(b))
		}
		seen[res.Header.Get("X-Test-Worker")] = true
	}
	if len(seen) != 2 {
		t.Fatal("not distributed", seen)
	}
	for _, path := range []string{"/panel", "/panel/login", "/api/limits", "/api/stats", "/metrics"} {
		r, e := http.Get(srv.URL + path)
		if e != nil {
			t.Fatal(e)
		}
		r.Body.Close()
		if r.StatusCode != 404 {
			t.Fatal(path, r.StatusCode)
		}
	}
	w, eRes, e := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/v3/provisioning_session", nil)
	if e != nil {
		t.Fatal(e, eRes)
	}
	owner := ""
	for i := 0; i < 3; i++ {
		_ = w.WriteMessage(websocket.TextMessage, []byte("hello"))
		_, b, e := w.ReadMessage()
		if e != nil {
			t.Fatal(e)
		}
		id := strings.SplitN(string(b), ":", 2)[0]
		if owner != "" && id != owner {
			t.Fatal("WS changed process")
		}
		owner = id
	}
	w.Close()
	p.Close()
	for _, ch := range p.children {
		select {
		case <-ch.exit:
		default:
			t.Fatal("child not reaped")
		}
	}
	r, e := http.Get(srv.URL + "/healthz")
	if e != nil {
		t.Fatal(e)
	}
	r.Body.Close()
	if r.StatusCode != 503 {
		t.Fatal(r.StatusCode)
	}
	t.Log("2 distinct child PIDs; exact POST body preserved; WS stayed on same PID; management routes blocked; inherited passwords stripped; all children reaped")
}
func TestWorkerFailureFailsClosed(t *testing.T) {
	c := testConfig(t)
	p, e := Start(context.Background(), c)
	if e != nil {
		t.Fatal(e)
	}
	defer p.Close()
	_ = p.children[0].cmd.Process.Kill()
	select {
	case <-p.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("failure not propagated")
	}
	p.Close()
	for _, ch := range p.children {
		select {
		case <-ch.exit:
		default:
			t.Fatal("orphan")
		}
	}
}
func TestInvalidWorkerLeavesNoChildren(t *testing.T) {
	c := testConfig(t)
	c.Binary = "/nonexistent/native-worker"
	if _, e := Start(context.Background(), c); e == nil {
		t.Fatal("missing worker accepted")
	}
	c = testConfig(t)
	c.command = func(_ string, _ ...string) *exec.Cmd { return exec.Command("/bin/sh", "-c", "exit 7") }
	if _, e := Start(context.Background(), c); e == nil {
		t.Fatal("dead worker accepted")
	}
}

package diagnostic

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestPrivateBoundedCapture(t *testing.T) {
	dir := privateTemp(t)
	r, err := New(dir, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"identifier":"EREREREREREREREREREREQ==","adi_pb":"AQ==","password":"DO-NOT-STORE","cookie":"DO-NOT-STORE"}`)
	row := Row{Status: 200, Queue: 12, Wall: 20, CPU: 8, Total: 35}
	for i := 0; i < 100; i++ {
		r.Record(row, body, []byte(`{"result":"Headers","X-Apple-I-MD":"RESPONSE-SECRET"}`))
	}
	r.Close()
	raw, err := os.ReadFile(filepath.Join(r.Dir, "request.json"))
	if err != nil {
		t.Fatal(err)
	}
	var input map[string]any
	if json.Unmarshal(raw, &input) != nil || len(input) != 2 || input["adi_pb"] != "AQ==" {
		t.Fatal("filtered sample wrong")
	}
	for _, name := range []string{"request.json", "timings.jsonl", "summary.json"} {
		p := filepath.Join(r.Dir, name)
		st, e := os.Stat(p)
		if e != nil || st.Mode().Perm() != 0600 {
			t.Fatal(name, st, e)
		}
		b, _ := os.ReadFile(p)
		if strings.Contains(string(b), "DO-NOT-STORE") || strings.Contains(string(b), "RESPONSE-SECRET") {
			t.Fatal("secret leaked")
		}
	}
	var summary map[string]any
	b, _ := os.ReadFile(filepath.Join(r.Dir, "summary.json"))
	if json.Unmarshal(b, &summary) != nil || summary["active"] != false || summary["request_saved"] != true || summary["observed_posts"].(float64) != 100 {
		t.Fatal(summary)
	}
	b, _ = os.ReadFile(filepath.Join(r.Dir, "timings.jsonl"))
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) != 10 {
		t.Fatal(len(lines))
	}
	var got Row
	if json.Unmarshal([]byte(lines[0]), &got) != nil || got.Result != "Headers" || got.Queue != 12 || got.CPU != 8 {
		t.Fatal(got)
	}
	t.Log("one filtered JSON0600;10 sampled rows/100POST;no password,cookie,response secret;close flushed")
}
func TestExpiryRaceAndBound(t *testing.T) {
	r, err := New(privateTemp(t), 30*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20000; j++ {
				r.Record(Row{Status: 429}, nil, nil)
			}
		}()
	}
	wg.Wait()
	<-r.done
	r.Close()
	before := r.seen.Load()
	r.Record(Row{Status: 200}, []byte(`{}`), nil)
	if r.seen.Load() != before || r.written.Load() > MaxRows {
		t.Fatal("expired or unbounded")
	}
	b, _ := os.ReadFile(filepath.Join(r.Dir, "summary.json"))
	var s map[string]any
	json.Unmarshal(b, &s)
	if s["active"] != false {
		t.Fatal(s)
	}
	t.Log("expiry automatic;concurrent bounded queue and max10000 rows;no writes after expiry")
}
func TestOffAndRejectUnsafeDirectory(t *testing.T) {
	if r, err := New("", 0); r != nil || err != nil {
		t.Fatal(r, err)
	}
	base := t.TempDir()
	unsafe := filepath.Join(base, "unsafe")
	os.Mkdir(unsafe, 0755)
	os.Chmod(unsafe, 0755)
	if _, err := New(unsafe, time.Minute); err == nil {
		t.Fatal("unsafe permissions accepted")
	}
	link := filepath.Join(base, "link")
	os.Symlink(base, link)
	if _, err := New(link, time.Minute); err == nil {
		t.Fatal("symlink accepted")
	}
	for _, d := range []time.Duration{0, -time.Second, 31 * time.Minute} {
		if _, err := New(base, d); err == nil {
			t.Fatal("bad duration")
		}
	}
}

func privateTemp(t *testing.T) string {
	t.Helper()
	p := t.TempDir()
	if err := os.Chmod(p, 0700); err != nil {
		t.Fatal(err)
	}
	return p
}

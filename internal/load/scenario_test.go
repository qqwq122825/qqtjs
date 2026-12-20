package load

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestFixtureShape(t *testing.T) {
	a, e := scenario("", "ws", "small", 0)
	if e != nil || len(a) != 3 || len(a[0].Send) != 0 || !a[0].matches([]byte(`{"X-Field-A":"demo-07","step":"S1"}`)) {
		t.Fatal(a, e)
	}
	if a[0].matches([]byte(`{"X-field-A":"demo-07","step":"S1"}`)) || a[0].matches([]byte(`{"X-Field-A":"demo-07","step":"S1","data":{}}`)) {
		t.Fatal("accepted renamed field or wrapper")
	}
	file := filepath.Join(t.TempDir(), "custom.json")
	if e = os.WriteFile(file, []byte(`[{"expect":{"hi":1}},{"send":{"x":1},"expect":{"out":2}}]`), 0600); e != nil {
		t.Fatal(e)
	}
	alt, e := scenario(file, "ws", "", 0)
	if e != nil || len(alt) != 2 || !alt[1].matches([]byte(`{"out":2}`)) {
		t.Fatal(alt, e)
	}
}
func TestClientMetrics(t *testing.T) {
	var m metrics
	m.add(200, time.Millisecond)
	m.add(429, 2*time.Millisecond)
	m.add(504, 3*time.Millisecond)
	m.add(0, time.Second)
	m.add(-1, time.Millisecond)
	if m.ok.Load() != 1 || m.busy.Load() != 1 || m.failed.Load() != 1 || m.bad.Load() != 1 || m.network.Load() != 1 || m.quantile(99, 4) < 3 || m.quantile(99, 4) > 3.04 {
		t.Fatal("invalid summary")
	}
}

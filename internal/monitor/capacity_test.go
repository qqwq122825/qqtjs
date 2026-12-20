package monitor

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDetectServerNow(t *testing.T) {
	m := NewMeter(Limits{Slots: 4, WSVMs: 2}, 4096)
	if !m.BeginWS() {
		t.Fatal("no slot")
	}
	m.Started(time.Millisecond, false)
	if !m.BeginPost() {
		t.Fatal("no post")
	}
	c, err := m.DetectCapacity()
	if err != nil {
		t.Fatal(err)
	}
	if c.Live != 1 || c.Posts != 1 || c.Cores < 1 || c.Cores > c.Logical || c.RSS < 1 || c.Available > c.Memory || c.FileLimit < 1 {
		t.Fatal(c)
	}
	m.EndWS()
	m.EndPost()
	t.Logf("real OS counters + simulated load counters: %+v", c)
}

func TestSampleVMIncrement(t *testing.T) {
	var p Costs
	p.observe(500<<20, 1, 0) // no baseline
	p.observe(20<<20, 0, 0)
	p.observe(100<<20, 2, 0)
	p.observe(75<<20, 1, 1) // ambiguous
	p.observe(80<<20, 0, 4)
	p.observe(21<<20, 0, 1)
	p.observe(-1, 2, 0)
	if p.WS != 40 || p.Post != 15 || p.WSCount != 1 || p.PostCount != 2 {
		t.Fatal(p)
	}
}

func TestLinuxCapacityHierarchy(t *testing.T) {
	write := func(path, value string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	root := t.TempDir()
	child := root + "/child"
	write(root+"/cpu.max", "250000 100000")
	write(child+"/cpu.max", "400000 100000")
	write(root+"/memory.max", "4294967296")
	write(root+"/memory.current", "1073741824")
	write(child+"/memory.high", "max")
	write(child+"/memory.max", "8589934592")
	write(child+"/memory.current", "1024")
	h := Capacity{Cores: 32, Memory: 98304, Available: 81000}
	mi := fmt.Sprintf("34 30 0:29 /slice %s rw - cgroup2 cgroup rw\n", root)
	if err := resolveGroups(&h, "0::/slice/child", mi); err != nil {
		t.Fatal(err)
	}
	if h.Cores != 2 || h.Memory != 4096 || h.Available != 3072 || !h.Cgroup {
		t.Fatal(h)
	}
	t.Logf("v2 parent quota: %d cores, %d MiB, %d available", h.Cores, h.Memory, h.Available)
	write(child+"/cpu.max", "invalid")
	if resolveGroups(&h, "0::/slice/child", mi) == nil {
		t.Fatal("invalid quota accepted")
	}
	if resolveGroups(&h, "0::/slice/nonexistent", mi) == nil {
		t.Fatal("missing path accepted")
	}
	v1 := t.TempDir()
	write(v1+"/cpu.cfs_quota_us", "50000")
	write(v1+"/cpu.cfs_period_us", "100000")
	write(v1+"/memory.limit_in_bytes", "2147483648")
	write(v1+"/memory.usage_in_bytes", "268435456")
	mi = fmt.Sprintf("10 11 0:11 / %s rw - cgroup cgroup rw,cpu,cpuacct,memory\n", v1)
	if err := resolveGroups(&h, "1:cpu,cpuacct,memory:/", mi); err != nil {
		t.Fatal(err)
	}
	if h.Cores != 1 || h.Memory != 2048 || h.Available != 1792 {
		t.Fatal(h)
	}
	t.Logf("v1: %d cores, %d MiB, %d available", h.Cores, h.Memory, h.Available)
}

func TestNativeRSSBudgetIncludesChildren(t *testing.T) {
	m := NewMeter(Limits{}, 1)
	m.EngineRSS = func() int64 { return 64 << 20 }
	if m.costRSS(16<<20) != 80<<20 {
		t.Fatal("native RSS missing")
	}
	m.EngineRSS = func() int64 { return -1 }
	if m.costRSS(16<<20) != -1 {
		t.Fatal("partial pool undercounted")
	}
	m.EngineRSS = nil
	if m.costRSS(16<<20) != 16<<20 {
		t.Fatal("single mode changed")
	}
}

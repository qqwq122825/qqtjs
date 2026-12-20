package monitor

import (
	"errors"
	"runtime"
	"syscall"

	"github.com/shirou/gopsutil/v3/host"
	"github.com/shirou/gopsutil/v3/mem"
)

// Capacity is read on this server, not supplied by the browser. Memory is MiB.
// Virtualization is informational; effective quotas, not the vendor, set limits.
type Capacity struct {
	OS             string `json:"os"`
	Virtualization string `json:"virtualization,omitempty"`
	Logical        int    `json:"logical_cpus"`
	Cores          int    `json:"cores"`
	Memory         int    `json:"memory_mib"`
	Available      int    `json:"available_mib"`
	Cgroup         bool   `json:"cgroup_limited"`
	FileLimit      uint64 `json:"file_limit"`
	RSS            int    `json:"rss_mib"`
	Live           int    `json:"live_vms"`
	Posts          int    `json:"active_posts"`
	Sample         Costs  `json:"samples"`
}

// Use only unambiguous samples relative to an idle RSS baseline. RSS also
// includes allocator caches and Go; these estimates can only raise unit costs.
type Costs struct {
	WS        int `json:"ws_delta_mib"`
	Post      int `json:"post_delta_mib"`
	WSCount   int `json:"ws_samples"`
	PostCount int `json:"post_samples"`
	idle      int64
}

func (p *Costs) observe(rss int64, ws, posts int) {
	if rss <= 0 {
		return
	}
	if ws == 0 && posts == 0 {
		p.idle = rss
		return
	}
	if p.idle <= 0 || rss <= p.idle || (ws > 0 && posts > 0) {
		return
	}
	divisor := int64(ws+posts) << 20
	per := int((rss - p.idle + divisor - 1) / divisor)
	if ws > 0 {
		p.WS = max(p.WS, per)
		p.WSCount++
	} else {
		p.Post = max(p.Post, per)
		p.PostCount++
	}
}

func (m *Meter) sampleCosts(rss int64) (Costs, int, int) {
	m.vm.Lock()
	defer m.vm.Unlock()
	m.vm.costs.observe(rss, m.vm.Live, m.vm.Posts)
	return m.vm.costs, m.vm.Live, m.vm.Posts
}

func (m *Meter) DetectCapacity() (Capacity, error) {
	c := Capacity{OS: runtime.GOOS, Logical: runtime.NumCPU()}
	c.Cores = min(c.Logical, runtime.GOMAXPROCS(0))
	v, err := mem.VirtualMemory()
	if err != nil || v.Total == 0 || v.Available > v.Total {
		return c, errors.New("memory unavailable")
	}
	c.Memory, c.Available = int(v.Total>>20), int(v.Available>>20)
	var files syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &files); err != nil {
		return c, err
	}
	c.FileLimit = uint64(files.Cur)
	if runtime.GOOS == "linux" {
		if err := readCgroups(&c); err != nil {
			return c, err
		}
		if kind, role, e := host.Virtualization(); e == nil && role == "guest" {
			c.Virtualization = kind
		}
	}
	rss, _ := resources()
	rss = m.costRSS(rss)
	if rss <= 0 || c.Cores <= 0 || c.Memory <= 0 {
		return c, errors.New("missing resource counters")
	}
	c.RSS = int((rss + (1 << 20) - 1) >> 20)
	c.Sample, c.Live, c.Posts = m.sampleCosts(rss)
	return c, nil
}

func (m *Meter) costRSS(rss int64) int64 {
	if rss < 0 {
		return -1
	}
	if m.EngineRSS != nil {
		extra := m.EngineRSS()
		if extra < 0 {
			return -1
		}
		return rss + extra
	}
	return rss
}

package panel

import (
	"errors"
	"fmt"
	"log"

	"qqtjs/internal/monitor"
	"qqtjs/internal/transport"
)

// Persist the elected ceilings, not ephemeral hardware counters. Only the
// server can attach this metadata. On a smaller machine recheck before use.
type autoSettings struct {
	Budget monitor.VMBudget `json:"budget"`
	Tuned  bool             `json:"tuned,omitempty"`
}
type hardwareReport struct {
	monitor.Capacity
	Estimated  bool `json:"estimated_costs"`
	SessionMax int  `json:"session_max"`
}

func planCapacity(cfg transport.Config, h monitor.Capacity, saved *autoSettings) (limitValues, *hardwareReport, error) {
	fail := func(msg string) (limitValues, *hardwareReport, error) { return limitValues{}, nil, errors.New(msg) }
	if h.Cores < 1 || h.Memory < 1 || h.Available <= 0 || h.Available > h.Memory || h.FileLimit < 1 || h.RSS < 1 {
		return fail("未能读取完整的 CPU、内存或文件描述符限制，设置未改变")
	}
	// Leave room for Go and the OS. Use at most 2/3 of the effective memory
	// and 3/4 of the currently available memory, including cgroup headroom.
	net := h.Memory - cfg.Memory - min(1024, h.Memory/4)
	b := cfg.VM
	estimated := b.Total == 0
	capMiB := min(2*h.Memory/3, 3*net/4, 3*h.Available/4)
	if estimated {
		// Accounting floor, not a claim about native RSS. No load is generated.
		b = monitor.VMBudget{Total: capMiB, WS: 32, Post: 32}
	} else {
		b.Total = min(capMiB, b.Total)
	}
	b.WS = max(b.WS, (h.Sample.WS*3+1)/2)
	b.Post = max(b.Post, (h.Sample.Post*3+1)/2)
	if saved != nil {
		if saved.Budget.Total <= 0 || saved.Budget.WS <= 0 || saved.Budget.Post <= 0 {
			return fail("自动预算文件无效")
		}
		b.Total = min(b.Total, saved.Budget.Total)
		b.Post = max(b.Post, saved.Budget.Post)
		b.WS = max(b.WS, saved.Budget.WS)
	}
	if b.Total < 1 || b.Ceiling(1) < 0 {
		return fail("扣除系统和 Go 预留后不足一个计算槽，未应用设置")
	}
	// Avoid a high CPU count consuming every byte reserved for resident work.
	native := b.Total * 3 / 4
	if cfg.WSVMs != 0 {
		native -= b.WS
	}
	if native < b.Post {
		return fail("可用内存不足以同时保留计算槽和 VM 余量，未应用设置")
	}
	slots := min(128, h.Cores, native/b.Post)
	// Reserve descriptors for files and management and sockets for HTTP.
	fdCap := int(min(h.FileLimit, uint64(1<<30))) - 64
	connections := min(cfg.Connections, fdCap) - slots - 16
	buffers := ((cfg.Memory << 19) - slots*cfg.Body) / cfg.Message
	maxSessions := min(monitor.MaxWS, connections, buffers)
	if maxSessions < 1 {
		return fail("可用连接、文件描述符或接收缓冲不足，未应用设置")
	}
	// Retain a quarter of the native envelope for bursts after provisioning.
	ws := min(maxSessions, max(0, (b.Total*3/4-slots*b.Post)/b.WS))
	if cfg.WSVMs == 0 { // respect a startup pause
		ws = 0
	}
	sessions := min(maxSessions, max(64, 2*ws))
	return limitValues{Slots: slots, Wait: 3, Sessions: sessions, WSVMs: &ws, Auto: &autoSettings{Budget: b}},
		&hardwareReport{Capacity: h, Estimated: estimated, SessionMax: maxSessions}, nil
}

func (c *capacity) detect(saved *autoSettings) (limitValues, *hardwareReport, error) {
	hw, err := c.readHardware()
	if err != nil {
		log.Printf("panel capacity detection: %v", err)
		return limitValues{}, nil, errors.New("无法读取服务端资源或容器配额，设置未改变")
	}
	return planCapacity(c.app.Config, hw, saved)
}

func (c *capacity) validate(v limitValues, hw *hardwareReport) error {
	// Manual values are operator-owned, not resource-derived recommendations.
	if v.Auto == nil || v.Auto.Tuned {
		return nil
	}
	cfg := v.resolve(c.app.Config)
	if hw != nil {
		if cfg.Slots > hw.Cores {
			return fmt.Errorf("识别到可用 CPU 为 %d 核，请降低槽位", hw.Cores)
		}
		if cfg.Sessions > hw.SessionMax {
			return fmt.Errorf("超出当前连接或缓冲预算，WS 会话数最多为 %d", hw.SessionMax)
		}
	}
	if err := cfg.ValidateVM(); err != nil {
		return err
	}
	if err := cfg.Validate(false); err != nil {
		return errors.New("超出连接数或内存预算，请降低槽位或 WS 会话数")
	}
	return nil
}

package panel

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"qqtjs/internal/monitor"
	"qqtjs/internal/transport"
)

const maxLimitsBytes = 1024

type limitValues struct {
	Slots    int           `json:"slots"`
	Wait     float64       `json:"queue_wait_seconds"`
	Sessions int           `json:"sessions,omitempty"`
	WSVMs    *int          `json:"ws_vms,omitempty"`
	Auto     *autoSettings `json:"auto_capacity,omitempty"`
}

type limitSources struct {
	Slots    string `json:"slots"`
	Wait     string `json:"queue_wait_seconds"`
	Sessions string `json:"sessions"`
	WSVMs    string `json:"ws_vms"`
}

type capacity struct {
	mu            sync.Mutex // serialize file changes and publishing; never on the request path
	path          string
	app           *transport.Server
	base, sources limitSources
	warning       string
	hardware      *hardwareReport
	readHardware  func() (monitor.Capacity, error)
}

// Only the single-process entry point owns the compute engine.
// The historical relay must not load these overrides into its own gates.
func (a *Access) RegisterLimits(mux *http.ServeMux, app *transport.Server, flags *flag.FlagSet) {
	c := &capacity{path: filepath.Join(a.stateDir, "limits.json"), app: app,
		base: limitSources{"auto", "default", "default", "default"}, readHardware: app.Meter.DetectCapacity}
	flags.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "slots":
			c.base.Slots = "flag"
		case "queue-wait":
			c.base.Wait = "flag"
		case "sessions":
			c.base.Sessions = "flag"
		case "ws-vms":
			c.base.WSVMs = "flag"
		}
	})
	c.sources = c.base
	if err := c.load(); err != nil {
		log.Printf("ignoring invalid limits.json: %v", err)
		c.warning = "无法加载 limits.json，已使用启动参数或默认值。请检查文件或重新保存。"
	}
	mux.HandleFunc("GET /api/limits", a.Protect(c.handle))
	mux.HandleFunc("POST /api/limits", a.Protect(c.handle))
}

func (c *capacity) load() error {
	f, err := os.Open(c.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxLimitsBytes+1))
	if err != nil {
		return err
	}
	v, err := parseLimits(b, true)
	if err != nil {
		return err
	}
	var hw *hardwareReport
	reduced := false
	if v.Auto != nil && !v.Auto.Tuned {
		if !v.Auto.Tuned && (v.WSVMs == nil || v.Sessions == 0) {
			return errors.New("incomplete automatic configuration")
		}
		if v.Sessions == 0 {
			v.Sessions = c.app.Config.Sessions
		}
		if v.WSVMs == nil {
			n := c.app.Config.WSVMs
			v.WSVMs = &n
		}
		fresh, report, err := c.detect(v.Auto)
		if err != nil {
			return err
		}
		hw = report
		prior := v.resolve(c.app.Config).Limits()
		v.Auto.Budget = fresh.Auto.Budget
		v.Slots = min(v.Slots, fresh.Slots)
		v.Sessions = min(v.Sessions, hw.SessionMax)
		*v.WSVMs = min(*v.WSVMs, v.Auto.Budget.Ceiling(v.Slots))
		if !v.Auto.Tuned {
			*v.WSVMs = min(*v.WSVMs, *fresh.WSVMs)
		}
		reduced = prior != v.resolve(c.app.Config).Limits()
	}
	if err := c.validate(v, hw); err != nil {
		return err
	}
	c.apply(v, hw)
	if reduced {
		c.warning = "重启后按当前资源收紧了自动预算，请重新识别并确认。"
	}
	return nil
}

// A missing sessions field inherits the startup value, including on restart.
// An explicit zero is invalid; zero is only the in-memory sentinel for omission.
func (v limitValues) resolve(cfg transport.Config) transport.Config {
	cfg.Slots = v.Slots
	cfg.QueueWait = time.Duration(math.Round(v.Wait * float64(time.Second)))
	if v.Sessions != 0 {
		cfg.Sessions = v.Sessions
	}
	if v.WSVMs != nil {
		cfg.WSVMs = *v.WSVMs
	}
	if v.Auto != nil {
		cfg.VM = v.Auto.Budget
	}
	return cfg
}

func parseLimits(b []byte, disk bool) (limitValues, error) {
	// Distinguish an explicit zero-second wait from a missing/null field.
	var in struct {
		Slots    int             `json:"slots"`
		Wait     *float64        `json:"queue_wait_seconds"`
		Sessions json.RawMessage `json:"sessions"`
		WSVMs    json.RawMessage `json:"ws_vms"`
		Auto     *autoSettings   `json:"auto_capacity"`
	}
	var zero limitValues
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if len(b) > maxLimitsBytes || d.Decode(&in) != nil || d.Decode(new(any)) != io.EOF {
		return zero, errors.New("设置格式错误，槽位和会话数必须是整数，等待时间以秒为单位")
	}
	if in.Slots < 1 {
		return zero, errors.New("计算槽位必须是正整数")
	}
	if in.Wait == nil || math.IsNaN(*in.Wait) || math.IsInf(*in.Wait, 0) || *in.Wait < 0 || *in.Wait >= float64(math.MaxInt64)/float64(time.Second) {
		return zero, errors.New("最长等待必须为可表示的非负秒数")
	}
	if !disk && in.Auto != nil {
		return zero, errors.New("自动预算只能由服务端生成")
	}
	v := limitValues{Slots: in.Slots, Wait: *in.Wait, Auto: in.Auto}
	if in.Sessions != nil && (json.Unmarshal(in.Sessions, &v.Sessions) != nil || v.Sessions < 1) {
		return zero, errors.New("WS 会话数必须是正整数")
	}
	if in.WSVMs != nil && (json.Unmarshal(in.WSVMs, &v.WSVMs) != nil || v.WSVMs == nil || *v.WSVMs < 0) {
		return zero, errors.New("WS 驻留 VM 上限必须是非负整数")
	}
	return v, nil
}

func (c *capacity) apply(v limitValues, hw *hardwareReport) {
	c.hardware = hw
	l := v.resolve(c.app.Config).Limits()
	l.ManualCapacity = v.Auto == nil || v.Auto.Tuned
	c.app.Meter.SetLimits(l)
	c.sources = limitSources{"panel", "panel", "panel", "panel"}
	if v.WSVMs == nil {
		c.sources.WSVMs = c.base.WSVMs
	}
	if v.Sessions == 0 {
		c.sources.Sessions = c.base.Sessions
	}
	if v.Auto != nil && !v.Auto.Tuned {
		c.sources = limitSources{"server", "server", "server", "server"}
	}
	c.warning = ""
}

func (c *capacity) update(v limitValues, reset bool, hw *hardwareReport) error {
	if reset {
		if err := os.Remove(c.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		c.app.Meter.SetLimits(c.app.Config.Limits())
		c.sources = c.base
		c.hardware = nil
		c.warning = ""
		return nil
	}
	if err := saveJSON(c.path, v); err != nil {
		return err
	}
	c.apply(v, hw)
	return nil
}

func (c *capacity) handle(w http.ResponseWriter, r *http.Request) {
	var next limitValues
	save := r.Method == http.MethodPost
	action := r.Header.Get("X-Panel-Action")
	reset, auto := action == "reset-limits", action == "auto-limits"
	if save {
		if r.Header.Get("Content-Type") != "application/json" || (!reset && !auto && action != "save-limits") {
			http.Error(w, "请使用面板保存设置", 403)
			return
		}
		b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxLimitsBytes))
		if err != nil {
			http.Error(w, "设置内容过长", 413)
			return
		}
		if reset || auto {
			if !bytes.Equal(bytes.TrimSpace(b), []byte("{}")) {
				http.Error(w, "自动识别或恢复默认只接受空对象", 400)
				return
			}
		} else {
			next, err = parseLimits(b, false)
			if err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
		}
	}

	c.mu.Lock()
	if save {
		hw := c.hardware
		if auto {
			var err error
			next, hw, err = c.detect(nil)
			if err != nil {
				c.mu.Unlock()
				http.Error(w, err.Error(), 422)
				return
			}
		} else if !reset {
			next.Auto = &autoSettings{Budget: c.app.Meter.Limits().VM, Tuned: true}
		}
		if !reset {
			if err := c.validate(next, hw); err != nil {
				c.mu.Unlock()
				http.Error(w, err.Error(), 400)
				return
			}
		}
		if err := c.update(next, reset, hw); err != nil {
			c.mu.Unlock()
			log.Printf("updating limits.json: %v", err)
			http.Error(w, "保存失败，请检查配置目录写权限，当前设置未改变", 500)
			return
		}
	}
	l := c.app.Meter.Limits()
	result := struct {
		limitValues
		Sources  limitSources     `json:"sources"`
		Warning  string           `json:"warning,omitempty"`
		Budget   monitor.VMBudget `json:"vm_budget"`
		Ceiling  int              `json:"ws_vm_budget_limit"`
		Hardware *hardwareReport  `json:"hardware,omitempty"`
	}{limitValues{Slots: l.Slots, Wait: l.QueueWait.Seconds(), Sessions: l.Sessions, WSVMs: &l.WSVMs}, c.sources, c.warning, l.VM, l.VM.Ceiling(l.Slots), c.hardware}
	c.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}

package monitor

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func readCgroups(c *Capacity) error {
	groups, err := os.ReadFile("/proc/self/cgroup")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	mounts, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return err
	}
	return resolveGroups(c, string(groups), string(mounts))
}

// Resolve the process's own mount root (including cgroup namespaces) and
// walk parent quotas too. Never inspect paths supplied by a panel request.
func resolveGroups(c *Capacity, groups, mounts string) error {
	for _, line := range strings.Split(strings.TrimSpace(groups), "\n") {
		if line == "" {
			continue
		}
		fields := strings.SplitN(line, ":", 3)
		if len(fields) != 3 || !filepath.IsAbs(fields[2]) {
			return errors.New("invalid cgroup membership")
		}
		path := filepath.Clean(fields[2])
		for _, controller := range strings.Split(fields[1], ",") {
			if controller != "" && controller != "cpu" && controller != "memory" {
				continue
			}
			found := false
			for _, entry := range strings.Split(mounts, "\n") {
				left, right, ok := strings.Cut(entry, " - ")
				if !ok {
					continue
				}
				a, b := strings.Fields(left), strings.Fields(right)
				if len(a) < 5 || len(b) < 3 {
					continue
				}
				if controller == "" {
					if b[0] != "cgroup2" {
						continue
					}
				} else if b[0] != "cgroup" || !strings.Contains(","+b[2]+",", ","+controller+",") {
					continue
				}
				root, mp := filepath.Clean(a[3]), filepath.Clean(a[4])
				if !filepath.IsAbs(mp) {
					continue
				}
				rel := path
				if path == root {
					rel = "/"
				} else if strings.HasPrefix(path, root+"/") {
					rel = strings.TrimPrefix(path, root)
				}
				dir := filepath.Join(mp, rel)
				if _, err := os.Stat(dir); err != nil {
					continue
				}
				found = true
				for {
					if err := readGroup(c, dir, controller); err != nil {
						return err
					}
					if dir == mp {
						break
					}
					dir = filepath.Dir(dir)
				}
				break
			}
			if !found {
				return fmt.Errorf("cannot resolve cgroup %q", controller)
			}
		}
	}
	return nil
}

func readGroup(c *Capacity, dir, controller string) error {
	read := func(name string) (string, error) {
		b, err := os.ReadFile(filepath.Join(dir, name))
		return strings.TrimSpace(string(b)), err
	}
	if controller != "memory" {
		var quota, period string
		if controller == "" {
			pair, err := read("cpu.max")
			if err == nil {
				f := strings.Fields(pair)
				if len(f) != 2 {
					return errors.New("bad cpu.max")
				}
				quota, period = f[0], f[1]
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			}
		} else {
			var err error
			quota, err = read("cpu.cfs_quota_us")
			if err != nil {
				return err
			}
			period, err = read("cpu.cfs_period_us")
			if err != nil {
				return err
			}
		}
		if quota != "" && quota != "max" && quota != "-1" {
			q, e := strconv.ParseInt(quota, 10, 64)
			p, f := strconv.ParseInt(period, 10, 64)
			if e != nil || f != nil || q <= 0 || p <= 0 {
				return errors.New("bad CPU quota")
			}
			if n := max(int64(1), q/p); n < int64(c.Cores) {
				c.Cores = int(n)
				c.Cgroup = true
			}
		}
	}
	if controller == "cpu" {
		return nil
	}
	limits, usage := []string{"memory.max", "memory.high"}, "memory.current"
	if controller == "memory" {
		limits, usage = []string{"memory.limit_in_bytes"}, "memory.usage_in_bytes"
	}
	for _, name := range limits {
		val, err := read(name)
		if controller == "" && errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if val == "max" {
			continue
		}
		limit, err := strconv.ParseUint(val, 10, 64)
		if err != nil {
			return err
		}
		inUse, err := read(usage)
		if err != nil {
			return err
		}
		used, err := strconv.ParseUint(inUse, 10, 64)
		if err != nil {
			return err
		}
		free := limit - min(limit, used)
		if limit>>20 < uint64(c.Memory) || free>>20 < uint64(c.Available) {
			c.Cgroup = true
			c.Memory = int(min(uint64(c.Memory), limit>>20))
			c.Available = int(min(uint64(c.Available), free>>20))
		}
	}
	return nil
}

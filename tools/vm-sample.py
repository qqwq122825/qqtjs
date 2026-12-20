#!/usr/bin/env python3
"""Read-only Linux sampler. Does not send requests or read request data."""
import argparse
import json
import time
from pathlib import Path

def pid_start(proc):
    # Field 2 (comm) may contain spaces and parentheses.
    return (proc / "stat").read_text().rsplit(")", 1)[1].split()[19]

def memory_group(proc, root):
    for line in (proc / "cgroup").read_text().splitlines():
        if line.startswith("0::"):
            rel = Path(line[3:].lstrip("/"))
            if ".." not in rel.parts and (root / rel / "memory.current").is_file():
                return root / rel
    return None

def kv(path):
    return {row[0].rstrip(":"): int(row[1]) for row in
            (line.split() for line in path.read_text().splitlines())
            if len(row) >= 2 and row[1].isdigit()}

def sample(proc, group, seconds, interval):
    key = pid_start(proc)
    start = time.monotonic()
    def events():
        return kv(group / "memory.events") if group and (group / "memory.events").exists() else {}
    before = events()
    first, last, peak, n = {}, {}, {}, 0
    while True:
        status = kv(proc / "status")
        last = {"rss_kib": status["VmRSS"]}
        if "VmHWM" in status:
            last["pid_lifetime_high_kib"] = status["VmHWM"]
        if group:
            for kind in ("current", "peak"):
                p = group / ("memory." + kind)
                if p.exists():
                    last["cgroup_" + kind + "_kib"] = int(p.read_text()) // 1024
        if pid_start(proc) != key:
            raise ValueError("PID changed during sampling")
        if not first:
            first = dict(last)
        for field, val in last.items():
            peak[field] = max(peak.get(field, 0), val)
        n += 1
        remaining = seconds - (time.monotonic() - start)
        if remaining <= 0:
            break
        time.sleep(min(interval, remaining))
    after = events()
    return {"samples": n, "first": first, "max_observed": peak, "last": last,
            "rss_rise_kib": peak["rss_kib"] - first["rss_kib"],
            "events_delta": {k: after[k]-before[k] for k in ("oom", "oom_kill", "high", "max")
                             if k in after and k in before} or None}

def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("pid", type=int)
    parser.add_argument("--phase", choices=["baseline","identifier","start","post1","post4","drain","mixed"], required=True)
    parser.add_argument("--seconds", type=int, default=20)
    parser.add_argument("--interval-ms", type=int, default=50)
    parser.add_argument("--cgroup", type=Path, help="override unified memory cgroup directory")
    args = parser.parse_args()
    if args.pid < 1 or not 1 <= args.seconds <= 3600 or not 10 <= args.interval_ms <= 1000:
        parser.error("PID > 0, seconds 1..3600, interval 10..1000 ms")
    try:
        proc = Path("/proc") / str(args.pid)
        group = args.cgroup or memory_group(proc, Path("/sys/fs/cgroup"))
        if group and not (group / "memory.current").is_file():
            parser.error("missing cgroup v2 memory.current")
        result = sample(proc, group, args.seconds, args.interval_ms/1000)
    except (OSError, ValueError, KeyError, IndexError) as exc:
        parser.error("cannot obtain stable Linux samples: " + str(exc))
    result.update(phase=args.phase, pid=args.pid, seconds=args.seconds, interval_ms=args.interval_ms)
    print(json.dumps(result, sort_keys=True))

if __name__ == "__main__":
    main()

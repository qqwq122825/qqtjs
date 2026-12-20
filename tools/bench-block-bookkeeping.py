#!/usr/bin/env python3
"""Bounded, synthetic emulator benchmark; never loads a production fixture."""
import argparse
import json
import platform
import statistics
import subprocess
from pathlib import Path

TEST = "guest::budget_bench::synthetic_bookkeeping_cost"


def summarize(stdout, packed):
    rows = []
    for line in stdout.splitlines():
        if "BOOKKEEPING_BENCH " in line:
            rows.append(json.loads(line.split("BOOKKEEPING_BENCH ", 1)[1]))
    variants = {"ProductionQuery", "SyntheticKnownCount", "BuiltinInstructionCap"}
    if packed:
        variants.add("PackedProduction")
    if {r["variant"] for r in rows} != variants:
        raise ValueError("missing/unexpected benchmark variants (zero tests is not success)")
    result = {}
    for variant in sorted(variants):
        group = [r for r in rows if r["variant"] == variant]
        if len(group) != 7 or {r["round"] for r in group} != set(range(7)):
            raise ValueError("expected one cold and six warm rounds per variant")
        for r in group:
            if not (r["synthetic_only"] and r["result"] == 42
                    and r["guest_instructions"] == 18000002
                    and r["hard_instruction_limit"] == 50000000
                    and r["hard_timeout_us"] == 5000000
                    and r["cold"] == (r["round"] == 0)):
                raise ValueError("result or protection invariant failed")
            if variant != "BuiltinInstructionCap" and r["blocks"] != 1000001:
                raise ValueError("block count mismatch")
        warm = [r for r in group if not r["cold"]]
        result[variant] = {
            "warm_rounds": len(warm),
            "median_wall_ms": statistics.median(r["wall_ms"] for r in warm),
            "median_thread_cpu_ms": (
                statistics.median(r["thread_cpu_ms"] for r in warm)
                if all(r["thread_cpu_ms"] is not None for r in warm) else None),
        }
    return {"synthetic_only": True, "real_request_speedup_measured": False,
            "host": platform.platform(), "variants": result, "rows": rows}


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--workspace", type=Path, required=True)
    p.add_argument("--target-dir", type=Path, required=True)
    p.add_argument("--cargo-config", type=Path)
    p.add_argument("--packed", action="store_true")
    p.add_argument("--output", type=Path, required=True)
    a = p.parse_args()
    if a.packed and not a.cargo_config:
        p.error("--packed requires the private, externally prepared Cargo patch")
    out = a.output.resolve()
    if out.exists():
        p.error("output already exists; preserve earlier evidence")
    out.mkdir(parents=True)
    cmd = ["cargo", "test", "--offline", "--release", "--target-dir",
           str(a.target_dir.resolve())]
    if a.cargo_config:
        cmd += ["--config", str(a.cargo_config.resolve())]
    # Selecting adi-macos also enables the required x86 architecture. Selecting
    # anisette alone enables an engine without x86 and uc_open returns ARCH.
    cmd += ["-p", "anisette", "-p", "adi-macos"]
    if a.packed:
        cmd += ["--features", "anisette/packed-block-metadata,adi-macos/packed-block-metadata"]
    cmd += [TEST, "--", "--ignored", "--exact", "--nocapture", "--test-threads=1"]
    r = subprocess.run(cmd, cwd=a.workspace.resolve(), universal_newlines=True,
                       stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    (out / "stdout.txt").write_text(r.stdout)
    (out / "stderr.txt").write_text(r.stderr)
    record = {"command": cmd, "cwd": str(a.workspace.resolve()), "exit_status": r.returncode}
    (out / "execution.json").write_text(json.dumps(record, indent=2) + "\n")
    if r.returncode:
        raise SystemExit("benchmark failed; preserved stdout/stderr at " + str(out))
    report = summarize(r.stdout, a.packed)
    (out / "summary.json").write_text(json.dumps(report, indent=2) + "\n")
    print(json.dumps({"report": str(out / "summary.json"), "variants": report["variants"],
                      "synthetic_only": True, "real_request_speedup_measured": False}))


if __name__ == "__main__":
    main()

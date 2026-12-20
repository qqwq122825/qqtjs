#!/usr/bin/env python3
"""Prepare an isolated copy of the pinned dependency, never edit Cargo's cache.
Experimental Linux watchdog only; no timeout/instruction budget is removed.
"""
import argparse, difflib, hashlib, json, shutil
from pathlib import Path
p=argparse.ArgumentParser()
p.add_argument('--unicorn-dir',required=True)
p.add_argument('--workspace',required=True)
p.add_argument('--output',required=True)
a=p.parse_args()
src=Path(a.unicorn_dir).resolve();workspace=Path(a.workspace).resolve();out=Path(a.output).resolve()
expected='af8d8281594036b2d3e7d65940999b444761e4410d3b5801c998667f59331364'
raw=(src/'uc.c').read_bytes()
if hashlib.sha256(raw).hexdigest()!=expected:raise SystemExit('unexpected Unicorn2.1.5 source; refusing to patch')
if out.exists():raise SystemExit('output exists; select fresh external build space')
# Avoid nesting a generated tree inside either authoritative source.
if out==workspace or workspace in out.parents or out==src or src in out.parents:raise SystemExit('external output directory required')
out.mkdir(parents=True,mode=0o700)
vendor=out/'unicorn-engine-sys';tree=out/'workspace'
shutil.copytree(src,vendor,ignore=shutil.ignore_patterns('.git'))
def ignore_workspace_build(path,names):
 return {n for n in names if n=='.git' or (n=='target' and Path(path).resolve()==workspace)}
shutil.copytree(workspace,tree,ignore=ignore_workspace_build)
assert (vendor/'qemu/target/i386/arch_memory_mapping.c').read_bytes()==(src/'qemu/target/i386/arch_memory_mapping.c').read_bytes()
s=raw.decode();fragment=(Path(__file__).with_name('unicorn-event-timer.c.inc')).read_text()
anchor='#define TIMEOUT_STEP 2 // microseconds'
assert s.count(anchor)==1;s=s.replace(anchor,fragment+'\n'+anchor)
start=s.index('uc_err uc_emu_start(');brace=s.index('{',start)
s=s[:brace+1]+"\n#if defined(__linux__)\n    struct qqtjs_timeout_event qqtjs_event;\n    bool qqtjs_event_active = false;\n#endif\n"+s[brace+1:]
old='    if (timeout) {\n        enable_emu_timer(uc, timeout * 1000); // microseconds -> nanoseconds\n    }'
new='    if (timeout) {\n#if defined(__linux__)\n        qqtjs_event_active = qqtjs_timeout_begin(uc, &qqtjs_event, timeout * 1000);\n        if (!qqtjs_event_active)\n#endif\n        {\n            enable_emu_timer(uc, timeout * 1000);\n        }\n    }'
assert s.count(old)==1;s=s.replace(old,new)
old='    if (timeout) {\n        // wait for the timer to finish\n        qemu_thread_join(&uc->timer);\n    }'
new='    if (timeout) {\n#if defined(__linux__)\n        if (qqtjs_event_active) {\n            qqtjs_timeout_finish(&qqtjs_event);\n        } else\n#endif\n        {\n            qemu_thread_join(&uc->timer);\n        }\n    }'
assert s.count(old)==1;s=s.replace(old,new)
(vendor/'uc.c').write_text(s)
patch=''.join(difflib.unified_diff(raw.decode().splitlines(True),s.splitlines(True),fromfile='a/uc.c',tofile='b/uc.c'))
(out/'unicorn-event.patch').write_text(patch)
# Only the isolated lock/workspace resolves this override. Production Cargo.lock
# and the official cached crate stay byte-identical.
cfg={'patch':{'crates-io':{'unicorn-engine-sys':{'path':str(vendor)}}}}
(out/'cargo-patch.json').write_text(json.dumps(cfg))
config=out/'cargo-patch.toml';config.write_text('[patch.crates-io]\nunicorn-engine-sys = { path = '+json.dumps(str(vendor))+' }\n')
assert (src/'uc.c').read_bytes()==raw
result={'workspace':str(tree),'vendor':str(vendor),'cargo_config':str(config),'upstream_uc_sha256':expected,'modified_uc_sha256':hashlib.sha256((vendor/'uc.c').read_bytes()).hexdigest(),'patch_sha256':hashlib.sha256((out/'unicorn-event.patch').read_bytes()).hexdigest()}
(out/'MANIFEST.json').write_text(json.dumps(result,indent=2)+'\n');print(json.dumps(result))

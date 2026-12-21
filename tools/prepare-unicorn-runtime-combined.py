#!/usr/bin/env python3
"""Compose pinned metadata + existing Linux event-watchdog in external space.

This changes host watchdog waiting, never guest algorithms or identity/state.
Existing metadata A/B still describes metadata only, NOT watchdog A/B: on
Linux both cohorts attempt event waiting in this separately built candidate.
"""
import argparse
import difflib
import hashlib
import json
import subprocess
import sys
from pathlib import Path


def sha(data):
    return hashlib.sha256(data).hexdigest()


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('--unicorn-dir', type=Path, required=True)
    p.add_argument('--workspace', type=Path, required=True)
    p.add_argument('--output', type=Path, required=True)
    a = p.parse_args()
    src, workspace, out = (x.resolve() for x in (a.unicorn_dir, a.workspace, a.output))
    if out.exists():
        p.error('fresh external output required; preserve previous candidates')
    if out == src or src in out.parents or out == workspace or workspace in out.parents:
        p.error('output must be outside authoritative source trees')
    tools = Path(__file__).resolve().parent
    out.mkdir(parents=True, mode=0o700)
    cmd = [sys.executable, str(tools / 'prepare-unicorn-block-meta.py'),
           '--unicorn-dir', str(src), '--workspace', str(workspace),
           '--output', str(out / 'base')]
    r = subprocess.run(cmd, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                       universal_newlines=True)
    (out / 'metadata-prepare.stdout').write_text(r.stdout)
    (out / 'metadata-prepare.stderr').write_text(r.stderr)
    if r.returncode:
        raise SystemExit('metadata preparation failed, exit=' + str(r.returncode))
    base = out / 'base'
    parent = json.loads((base / 'MANIFEST.json').read_text())
    vendor = Path(parent['vendor'])
    old = (vendor / 'uc.c').read_bytes()
    if sha(old) != 'ab30ba23998ecfb379ea67d68673cd78c2e88537f62caa82397680763eb233e6':
        raise SystemExit('unexpected metadata parent; no timer patch applied')
    (out / 'uc.c.before-event').write_bytes(old)
    (out / 'METADATA-PARENT.json').write_text(json.dumps(parent, indent=2) + '\n')
    s = old.decode()
    fragment = (tools / 'unicorn-event-timer.c.inc').read_text()
    counters = '''
#if defined(__linux__)
#include <stdio.h>
static unsigned long long qqtjs_watchdog_attempts;
static unsigned long long qqtjs_watchdog_fallbacks;
static void qqtjs_watchdog_observe(bool event_active)
{
    if (!event_active) {
        __atomic_add_fetch(&qqtjs_watchdog_fallbacks, 1, __ATOMIC_RELAXED);
    }
    unsigned long long n = __atomic_add_fetch(&qqtjs_watchdog_attempts, 1,
                                              __ATOMIC_RELAXED);
    if ((n & 1023ULL) == 0) {
        unsigned long long f = __atomic_load_n(&qqtjs_watchdog_fallbacks,
                                               __ATOMIC_RELAXED);
        fprintf(stderr, "QQTJS_EVENT_WATCHDOG attempts=%llu fallbacks=%llu\\n", n, f);
    }
}
#endif
'''
    anchor = '#define TIMEOUT_STEP 2 // microseconds'
    assert s.count(anchor) == 1
    s = s.replace(anchor, fragment + '\n' + counters + '\n' + anchor)
    start = s.index('uc_err uc_emu_start(')
    brace = s.index('{', start)
    s = s[:brace+1] + '''
#if defined(__linux__)
    struct qqtjs_timeout_event qqtjs_event;
    bool qqtjs_event_active = false;
#endif
''' + s[brace+1:]
    old_start = '''    if (timeout) {
        enable_emu_timer(uc, timeout * 1000); // microseconds -> nanoseconds
    }'''
    new_start = '''    if (timeout) {
#if defined(__linux__)
        qqtjs_event_active = qqtjs_timeout_begin(uc, &qqtjs_event, timeout * 1000);
        qqtjs_watchdog_observe(qqtjs_event_active);
        if (!qqtjs_event_active)
#endif
        {
            enable_emu_timer(uc, timeout * 1000);
        }
    }'''
    assert s.count(old_start) == 1
    s = s.replace(old_start, new_start)
    old_end = '''    if (timeout) {
        // wait for the timer to finish
        qemu_thread_join(&uc->timer);
    }'''
    new_end = '''    if (timeout) {
#if defined(__linux__)
        if (qqtjs_event_active) {
            qqtjs_timeout_finish(&qqtjs_event);
        } else
#endif
        {
            qemu_thread_join(&uc->timer);
        }
    }'''
    assert s.count(old_end) == 1
    s = s.replace(old_end, new_end)
    assert s.count('uc_err qqtjs_uc_enable_block_metadata_v1') == 1
    (vendor / 'uc.c').write_text(s)
    delta = ''.join(difflib.unified_diff(old.decode().splitlines(True),
                   s.splitlines(True), fromfile='a/uc.c', tofile='b/uc.c'))
    (out / 'metadata-parent-to-event.patch').write_text(delta)
    whole = ''
    for rel, digest in parent['upstream_hashes'].items():
        pristine = (src / rel).read_bytes()
        assert sha(pristine) == digest
        changed = (vendor / rel).read_bytes()
        whole += ''.join(difflib.unified_diff(pristine.decode().splitlines(True),
                         changed.decode().splitlines(True),
                         fromfile='a/' + rel, tofile='b/' + rel))
    (out / 'combined-upstream.patch').write_text(whole)
    result = dict(parent)
    result.update({
        'generation': 'metadata-plus-event-watchdog-v1',
        'modified_hashes': {rel: sha((vendor / rel).read_bytes())
                            for rel in parent['upstream_hashes']},
        'parent_uc_sha256': sha(old),
        'parent_uc_copy': str(out / 'uc.c.before-event'),
        'combined_patch_sha256': sha(whole.encode()),
        'metadata_patch_sha256': parent['patch_sha256'],
        'patch_sha256': sha(whole.encode()),
        'patch_path': str(out / 'combined-upstream.patch'),
        'event_scope': 'Linux, both metadata cohorts; not a timer-randomized A/B',
        'fallback': 'original watchdog on setup error or timeout beyond supported range',
        'diagnostics': 'only fixed attempts/fallback counters every1024 timer starts',
        'guest_algorithms_or_identity_changed': False,
        'request_or_header_values_logged': False,
        'native_c_abi_changed': False,
        'instruction_budget_unchanged': True,
        'wall_timeout_unchanged': True,
        'default_enabled': False,
    })
    # Keep no misleading current-vendor manifest with pre-composition hashes.
    (base / 'MANIFEST.json').write_text(json.dumps(result, indent=2) + '\n')
    (out / 'MANIFEST.json').write_text(json.dumps(result, indent=2) + '\n')
    assert all(sha((src / rel).read_bytes()) == digest
               for rel, digest in parent['upstream_hashes'].items())
    print(json.dumps(result))


if __name__ == '__main__':
    main()

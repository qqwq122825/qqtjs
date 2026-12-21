#!/usr/bin/env python3
"""Prepare a nondefault Linux x86-64 native-compiler candidate externally.

Only Unicorn's CMake compiler selection changes, inside the existing Linux
x86-64 guard. Keep Release -O3, generic ISA, runtime C sources, guest code,
identities, budgets and timeouts unchanged. Do not change global CC or rebuild
other native dependencies with this compiler. Effective compiler and flags,
functional regression and performance must be checked on the target host.
"""
import argparse
import difflib
import hashlib
import json
import shutil
from pathlib import Path

BUILD_RS_SHA = '451cb8278b532e5f727580e81c4c0e27272e13c447c8fd97e0bf94ca18d7c62a'
GENERATION = 'metadata-plus-event-watchdog-host-o3-v1'


def sha(data):
    return hashlib.sha256(data).hexdigest()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--parent-manifest', type=Path, required=True)
    parser.add_argument('--compiler', type=Path, required=True)
    parser.add_argument('--output', type=Path, required=True)
    args = parser.parse_args()
    if not args.compiler.is_absolute():
        parser.error('absolute target-host compiler path required')
    compiler = str(args.compiler)
    if any(c in compiler for c in ('\n', '\r', '\x00')):
        parser.error('compiler path contains a control character')
    manifest_path = args.parent_manifest.resolve()
    parent = json.loads(manifest_path.read_text())
    if parent.get('generation') != GENERATION:
        parser.error('exact event-plus-metadata O3 parent generation required')
    vendor = Path(parent['vendor']).resolve()
    workspace = Path(parent['workspace']).resolve()
    output = args.output.resolve()
    if output.exists():
        parser.error('fresh external output required; existing artifacts are never reused')
    for source in (vendor, workspace, manifest_path.parent):
        if output == source or source in output.parents or output in source.parents:
            parser.error('output must not overlap parent/source trees')
    expected = dict(parent['modified_hashes'])
    expected['build.rs'] = BUILD_RS_SHA
    original = {rel: (vendor / rel).read_bytes() for rel in expected}
    if any(sha(original[rel]) != digest for rel, digest in expected.items()):
        parser.error('pinned parent source hash mismatch')
    old = original['build.rs'].decode('utf-8')
    anchor = '        config.define("CMAKE_C_FLAGS_RELEASE", "-O3 -DNDEBUG");'
    if old.count(anchor) != 1:
        parser.error('expected unique Linux x86-64 O3 configuration site')
    replacement = anchor + '\n        config.define("CMAKE_C_COMPILER", ' + json.dumps(compiler) + ');'
    changed = old.replace(anchor, replacement)
    if ''.join(changed.split()) == ''.join(old.split()):
        parser.error('whitespace-only candidate rejected')
    output.mkdir(parents=True, mode=0o700)
    copied_vendor = output / 'unicorn-engine-sys'
    copied_workspace = output / 'workspace'
    shutil.copytree(vendor, copied_vendor, ignore=shutil.ignore_patterns('.git'))
    def ignore(directory, names):
        return {name for name in names if name == '.git' or
                (name == 'target' and Path(directory).resolve() == workspace)}
    shutil.copytree(workspace, copied_workspace, ignore=ignore)
    (copied_vendor / 'build.rs').write_text(changed)
    (output / 'build.rs.parent').write_bytes(original['build.rs'])
    delta = ''.join(difflib.unified_diff(old.splitlines(True), changed.splitlines(True),
                    fromfile='a/build.rs', tofile='b/build.rs'))
    patch_path = output / 'host-compiler.patch'
    patch_path.write_text(delta)
    config_path = output / 'cargo-patch.toml'
    config_path.write_text('[patch.crates-io]\nunicorn-engine-sys = { path = ' +
                           json.dumps(str(copied_vendor)) + ' }\n')
    result = dict(parent)
    result.update({
        'generation': 'metadata-plus-event-watchdog-host-compiler-v1',
        'parent_generation': GENERATION,
        'parent_manifest': str(manifest_path),
        'parent_manifest_sha256': sha(manifest_path.read_bytes()),
        'vendor': str(copied_vendor), 'workspace': str(copied_workspace),
        'cargo_config': str(config_path),
        'parent_hashes': expected,
        'modified_hashes': {rel: sha((copied_vendor / rel).read_bytes()) for rel in expected},
        'host_patch': str(patch_path), 'host_patch_sha256': sha(delta.encode()),
        'host_release_flags_before': '-O3 -DNDEBUG',
        'host_release_flags_candidate': '-O3 -DNDEBUG',
        'host_scope': 'Linux x86-64 compiler selection only; effective compiler and flags require inspection',
        'host_compiler_candidate': compiler,
        'global_CC_changed': False,
        'other_native_dependency_compiler_changed': False,
        'cpu_isa_tuning_changed': False, 'runtime_c_sources_changed': False,
        'guest_source_or_identity_state_changed': False,
        'instruction_budget_unchanged': True, 'wall_timeout_unchanged': True,
        'default_enabled': False, 'production_deployed': False,
        'real_speedup_measured': False, 'functional_equivalence_proven': False,
    })
    (output / 'MANIFEST.json').write_text(json.dumps(result, indent=2) + '\n')
    if any((vendor / rel).read_bytes() != original[rel] for rel in expected):
        raise SystemExit('parent changed during preparation')
    print(json.dumps(result))


if __name__ == '__main__':
    main()

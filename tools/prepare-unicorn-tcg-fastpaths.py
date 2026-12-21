#!/usr/bin/env python3
"""Prepare the already-deployed TCG source profile in fresh external space.

This is a source preparer, not a deployment command or performance claim.
It composes the pinned metadata-analysis and move-dispatch patches on the
existing event-watchdog/GCC8/O3 vendor. Global ISA, budgets, invalidation and
all guest/cryptographic code stay unchanged. An explicit current Rust
workspace is required, rather than silently reusing an old manifest's copy.
"""
import argparse
import hashlib
import json
import re
import shutil
import subprocess
from pathlib import Path

PARENT_GENERATION = 'metadata-plus-event-watchdog-host-compiler-v1'
GENERATION = 'metadata-event-compiler-tcg-fastpaths-v1'
FFI_FEATURES = ['packed-block-metadata-ab', 'stage-host-cpu']
BEFORE = {
    'uc.c': '69cb58720a772bc6b3c419811d3123cefa62483d8136999219b98aad87ce6c09',
    'include/uc_priv.h': 'abeaa01b4d9aef523b5e79117ad1ff1c4cf79f3d3a863b92160f01015d1b15a3',
    'qemu/accel/tcg/translator.c': '30d21f71940d703e17a88ea5ebad701592fa42ae77db6fb92bab6c2270cf1d17',
    'build.rs': '329039874ec5d98cba3b93a099d8c0c540842adfe8c5bb0f0002388f999c0e02',
    'qemu/tcg/optimize.c': '3f65a03776efb29d6a744b414ba3a02de4a0c4266447a47ccc585364f52e2d0d',
    'qemu/tcg/tcg.c': 'a268c608c33d7f6072f5f1720e55fdaea83cc1111baee3a680894bcd51bd1f18',
    'CMakeLists.txt': '7aca7f0bbe03180132adcebebe9789aa69d02845fa4599b508f853aec6467aca',
}
AFTER = {
    'qemu/tcg/optimize.c': '2df71d6a365ba772a4f9fda38d3b45d563d224c71550171f661c3fcc52108bed',
    'qemu/tcg/tcg.c': 'c95b8adc44992810e2e95c9d429951727414193596d934c04d08a4cf1b3d6ee8',
}
PATCHES = [
    ('tcg-metadata-analysis.patch', '5c2f743770142f9ce22d139aba3eebed4f8583051f05d3348b8f96db82b40c52'),
    ('tcg-move-dispatch.patch', 'b14eb64886c85d36ef2fe9723052f7bab770ceb3650368bfa67842d0e1747af5'),
]


def sha(data):
    return hashlib.sha256(data).hexdigest()


def normalize_sys_lock(text, version):
    """Change only registry source/checksum metadata for the one path patch."""
    matches = []
    for m in re.finditer(r'(?ms)^\[\[package\]\]\n.*?(?=^\[\[package\]\]|\Z)', text):
        block = m.group(0)
        if re.search(r'(?m)^name = "unicorn-engine-sys"$', block):
            matches.append((m, block))
    if len(matches) != 1:
        raise ValueError('exactly one unicorn-engine-sys lock entry required')
    m, block = matches[0]
    if not re.search(r'(?m)^version = "' + re.escape(version) + r'"$', block):
        raise ValueError('vendor and pinned lock version differ')
    sources = re.findall(r'(?m)^source = "([^"]+)"$', block)
    if sources and sources != ['registry+https://github.com/rust-lang/crates.io-index']:
        raise ValueError('unsupported source identity for path patch')
    new = ''.join(line for line in block.splitlines(True)
                  if not line.startswith(('source = ', 'checksum = ')))
    return text[:m.start()] + new + text[m.end():]


def workspace_files(root):
    result = {}
    for f in root.rglob('*'):
        rel = f.relative_to(root)
        if '.git' in rel.parts or (rel.parts and rel.parts[0] == 'target'):
            continue
        if f.is_file():
            result[rel.as_posix()] = sha(f.read_bytes())
    return result


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('--parent-manifest', type=Path, required=True)
    p.add_argument('--workspace', type=Path, required=True)
    p.add_argument('--output', type=Path, required=True)
    a = p.parse_args()
    try:
        manifest = a.parent_manifest.resolve()
        parent = json.loads(manifest.read_text())
        if parent.get('generation') != PARENT_GENERATION:
            p.error('exact event/metadata/GCC8/O3 parent generation required')
        vendor = Path(parent['vendor']).resolve()
        workspace = a.workspace.resolve()
        output = a.output.resolve()
        if output.exists():
            p.error('fresh external output required; existing artifacts are never overwritten')
        for source in (vendor, workspace, manifest.parent):
            if output == source or source in output.parents or output in source.parents:
                p.error('output must not overlap source or parent trees')
        if not (workspace / 'Cargo.toml').is_file() or not (workspace / 'Cargo.lock').is_file():
            p.error('explicit current Rust workspace and lock required')
        expected = dict(parent['modified_hashes'])
        expected.update(BEFORE)
        original = {rel: (vendor / rel).read_bytes() for rel in expected}
        if any(sha(original[rel]) != value for rel, value in expected.items()):
            p.error('pinned parent source hash mismatch')
        patch_dir = Path(__file__).resolve().parent / 'native-patches'
        for name, digest in PATCHES:
            if sha((patch_dir / name).read_bytes()) != digest:
                p.error('pinned native patch hash mismatch')
        package = (vendor / 'Cargo.toml').read_text()
        version = re.search(r'(?m)^version\s*=\s*"([^"]+)"', package).group(1)
        lock_before = (workspace / 'Cargo.lock').read_bytes()
        lock_after = normalize_sys_lock(lock_before.decode('utf-8'), version).encode('utf-8')
        workspace_before = workspace_files(workspace)
    except (OSError, ValueError, KeyError, AttributeError) as error:
        p.error(str(error))
    output.mkdir(parents=True, mode=0o700)
    copied_vendor = output / 'unicorn-engine-sys'
    copied_workspace = output / 'workspace'
    shutil.copytree(str(vendor), str(copied_vendor), ignore=shutil.ignore_patterns('.git'))
    def ignore(directory, names):
        return {n for n in names if n == '.git' or
                (n == 'target' and Path(directory).resolve() == workspace)}
    shutil.copytree(str(workspace), str(copied_workspace), ignore=ignore)
    records = []
    for name, digest in PATCHES:
        cmd = ['patch', '-p1', '-i', str(patch_dir / name)]
        r = subprocess.run(cmd, cwd=str(copied_vendor), stdout=subprocess.PIPE,
                           stderr=subprocess.PIPE, universal_newlines=True)
        records.append({'command': cmd, 'stdout': r.stdout,
                        'stderr': r.stderr, 'exit': r.returncode})
        if r.returncode:
            (output / 'PREPARE-ERROR.json').write_text(json.dumps(records, indent=2) + '\n')
            raise SystemExit('patch failed; retained external output for inspection')
    expected_after = dict(expected)
    expected_after.update(AFTER)
    if any(sha((copied_vendor / rel).read_bytes()) != value
           for rel, value in expected_after.items()):
        raise SystemExit('prepared native hash mismatch; no deployment performed')
    (copied_workspace / 'Cargo.lock').write_bytes(lock_after)
    copied_files = workspace_files(copied_workspace)
    allowed = dict(workspace_before)
    allowed['Cargo.lock'] = sha(lock_after)
    if copied_files != allowed or workspace_files(workspace) != workspace_before:
        raise SystemExit('unexpected workspace/source change')
    if any((vendor / rel).read_bytes() != data for rel, data in original.items()):
        raise SystemExit('parent changed during preparation')
    config = output / 'cargo-patch.toml'
    config.write_text('[patch.crates-io]\nunicorn-engine-sys = { path = ' +
                      json.dumps(str(copied_vendor)) + ' }\n')
    result = {
        'generation': GENERATION, 'parent_generation': PARENT_GENERATION,
        'parent_manifest': str(manifest), 'parent_manifest_sha256': sha(manifest.read_bytes()),
        'vendor': str(copied_vendor), 'workspace': str(copied_workspace),
        'workspace_input': str(workspace), 'cargo_config': str(config),
        'parent_hashes': expected, 'modified_hashes': expected_after,
        'patch_hashes': dict(PATCHES),
        'lock_before_sha256': sha(lock_before), 'lock_after_sha256': sha(lock_after),
        'lock_change_scope': 'one sys crate registry source/checksum metadata only; no version changes',
        'explicit_workspace_code_unchanged': True,
        'host_release_flags': '-O3 -DNDEBUG', 'cpu_isa_tuning_changed': False,
        'guest_or_cryptographic_algorithm_changed': False,
        'instruction_budget_unchanged': True, 'wall_timeout_unchanged': True,
        'patch_commands': records, 'default_build_changed': False,
        'ffi_features': list(FFI_FEATURES),
        'source_profile_only': True, 'native_binary_rebuilt': False,
        'binary_hash_reproducibility_proven': False, 'real_speedup_proven': False,
        'production_deployed': False,
    }
    (output / 'MANIFEST.json').write_text(json.dumps(result, indent=2) + '\n')
    print(json.dumps(result))


if __name__ == '__main__':
    main()

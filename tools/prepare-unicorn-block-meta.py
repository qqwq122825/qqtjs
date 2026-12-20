#!/usr/bin/env python3
"""Prepare nondefault private block-metadata extension in external build space.
No code/identity/header caching; no budget, instruction or timeout removal.
"""
import argparse,difflib,hashlib,json,shutil
from pathlib import Path
p=argparse.ArgumentParser();p.add_argument('--unicorn-dir',required=True);p.add_argument('--workspace',required=True);p.add_argument('--output',required=True);a=p.parse_args()
src=Path(a.unicorn_dir).resolve();workspace=Path(a.workspace).resolve();out=Path(a.output).resolve()
expected={'uc.c':'af8d8281594036b2d3e7d65940999b444761e4410d3b5801c998667f59331364','include/uc_priv.h':'622e9eda4160f8f1c9d1b02730f11d8bcf352d3df0fc8b5732e353b31f43ab78','qemu/accel/tcg/translator.c':'04dcdbb2877f29c97d05395f6d4896e3c996dbb12101634126d5421fb4458e4d'}
raw={rel:(src/rel).read_bytes() for rel in expected}
for rel,digest in expected.items():
 if hashlib.sha256(raw[rel]).hexdigest()!=digest:raise SystemExit('unexpected pinned upstream source: '+rel)
if out.exists() or out==workspace or workspace in out.parents or out==src or src in out.parents:raise SystemExit('fresh external output required')
out.mkdir(parents=True,mode=0o700);vendor=out/'unicorn-engine-sys';tree=out/'workspace'
shutil.copytree(src,vendor,ignore=shutil.ignore_patterns('.git'))
def ignore(path,names):return {n for n in names if n=='.git' or(n=='target' and Path(path).resolve()==workspace)}
shutil.copytree(workspace,tree,ignore=ignore)
assert (vendor/'qemu/target/i386/arch_memory_mapping.c').read_bytes()==(src/'qemu/target/i386/arch_memory_mapping.c').read_bytes()
header=raw['include/uc_priv.h'].decode();anchor='    bool init_done;       // Whether the initialization is done.'
assert header.count(anchor)==1
header=header.replace(anchor,anchor+'\n    bool qqtjs_block_meta_v1; // opt-in private byte-size/icount block callback ABI')
(vendor/'include/uc_priv.h').write_text(header)
source=raw['uc.c'].decode()+"""
// Private extension: call only immediately after uc_open, before any init/map.
// Fresh translated blocks carry exact metadata; no lookup cache is introduced.
UNICORN_EXPORT
uc_err qqtjs_uc_enable_block_metadata_v1(uc_engine *uc)
{
    if (uc == NULL) return UC_ERR_HANDLE;
    if (uc->init_done) return UC_ERR_ARG;
    if (uc->arch != UC_ARCH_X86 || uc->mode != UC_MODE_64) return UC_ERR_ARCH;
    uc->qqtjs_block_meta_v1 = true;
    return UC_ERR_OK;
}
"""
(vendor/'uc.c').write_text(source)
translator=raw['qemu/accel/tcg/translator.c'].decode();anchor='        tcg_op->args[1] = db->tb->size;'
assert translator.count(anchor)==1
translator=translator.replace(anchor,anchor+"""
        // Both source fields are uint16_t from this exact TranslationBlock.
        // Preserve zero-size invalid-instruction behavior. CODE hooks unchanged.
        if (uc->qqtjs_block_meta_v1 && db->tb->size != 0) {
            tcg_op->args[1] |= ((uint32_t)db->tb->icount) << 16;
        }
""")
(vendor/'qemu/accel/tcg/translator.c').write_text(translator)
patch=''
for rel in expected:
 changed=(vendor/rel).read_text();patch+=''.join(difflib.unified_diff(raw[rel].decode().splitlines(True),changed.splitlines(True),fromfile='a/'+rel,tofile='b/'+rel))
(out/'unicorn-block-meta.patch').write_text(patch)
config=out/'cargo-patch.toml';config.write_text('[patch.crates-io]\nunicorn-engine-sys = { path = '+json.dumps(str(vendor))+' }\n')
assert all((src/rel).read_bytes()==raw[rel] for rel in expected)
manifest={'workspace':str(tree),'vendor':str(vendor),'cargo_config':str(config),'upstream_hashes':expected,'modified_hashes':{rel:hashlib.sha256((vendor/rel).read_bytes()).hexdigest() for rel in expected},'patch_sha256':hashlib.sha256((out/'unicorn-block-meta.patch').read_bytes()).hexdigest(),'default_enabled':False,'extension':'qqtjs_uc_enable_block_metadata_v1','instruction_budget_unchanged':True,'wall_timeout_unchanged':True}
(out/'MANIFEST.json').write_text(json.dumps(manifest,indent=2)+'\n');print(json.dumps(manifest))

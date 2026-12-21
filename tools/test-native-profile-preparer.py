#!/usr/bin/env python3
"""Small offline checks; full pinned-source composition is a separate target gate."""
import importlib.util
import tempfile
import unittest
from pathlib import Path
HERE = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location('preparer', str(HERE / 'prepare-unicorn-tcg-fastpaths.py'))
p = importlib.util.module_from_spec(spec)
spec.loader.exec_module(p)
class LockTests(unittest.TestCase):
    def test_required_ffi_features(self):
        self.assertEqual(p.FFI_FEATURES, ['packed-block-metadata-ab', 'stage-host-cpu'])
    def sample(self):
        return 'version = 3\n\n[[package]]\nname = "unicorn-engine-sys"\nversion = "2.1.5"\nsource = "registry+https://github.com/rust-lang/crates.io-index"\nchecksum = "abc"\ndependencies = ["cc"]\n\n[[package]]\nname = "other"\nversion = "1.0"\nsource = "keep"\nchecksum = "keep"\n'
    def test_only_sys_source_metadata(self):
        s=self.sample(); out=p.normalize_sys_lock(s,'2.1.5')
        self.assertEqual(out,s.replace('source = "registry+https://github.com/rust-lang/crates.io-index"\n','').replace('checksum = "abc"\n',''))
        self.assertEqual(p.normalize_sys_lock(out,'2.1.5'),out)
    def test_mismatch_rejected(self):
        with self.assertRaises(ValueError):p.normalize_sys_lock(self.sample(),'9.0')
    def test_duplicate_rejected(self):
        with self.assertRaises(ValueError):p.normalize_sys_lock(self.sample()+self.sample(),'2.1.5')
    def test_unexpected_source_rejected(self):
        with self.assertRaises(ValueError):p.normalize_sys_lock(self.sample().replace('registry+https://github.com/rust-lang/crates.io-index','git+untrusted'),'2.1.5')
if __name__=='__main__':unittest.main()

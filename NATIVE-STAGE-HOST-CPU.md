# Nondefault stage current-thread CPU measurement

This is instrumentation, not a speed optimization. Production is not modified.
Build Rust explicitly with `--features packed-block-metadata-ab,stage-host-cpu` only in an isolated candidate. Default/legacy16 and17word exports retain duration-only capture; no per-stageCPU clock reads. Native ABI version2 stays unchanged, capability0x400 advertises opt-in34word output: wall16 / accounting1 / current-threadCPU16 / valid-mask1. Go negotiates that capability; old archives stay17word. Rebuild matching Go and Rust before any proposed deployment.

Linux CLOCK_THREAD_CPUTIME_ID only. Failure, unsupported OS, unvisited slot or backwards counter remain unmeasured, NOT zeroCPU; mask distinguishes a validzero. No processCPU fallback. Span CPU includes host translation AND execution on the caller thread, not other threads. Nested stages cannot be summed; wall-minus-threadCPU is not proof of a particularlock. Additional translation instrumentation is still needed to split the two.

Optional numeric `native_stage_thread_cpu_ms` appears only in private timing metadata/rollingPOST stats, not computed responses. No request/header values, identities or stacks retained. Legacy JSON omits the optionalCPU trace. TLS nesting/unwind/thread isolation and bounded arrays retained. No changes to guest code, budgets/timeouts, invalidation or VM/user isolation. No crossusercache/replay.

Acceptance: preserve legacy buffers and invalid-input replies; guardword test for34word writes; public sleep/busy-loop clock controls on Linux; mask/failure/unsupported tests; synthetic POST+WS metadata-only propagation and no payload on disk. Local Darwin fallback tests are NOT Linuxclock or actualCoreADI performance proof. Linux native/Go regressions required before promotion; new restart approval required.

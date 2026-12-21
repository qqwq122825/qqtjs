# Bounded first-frame admission candidate

Evidence: phase5 POST Headers CPU448ms, queue1906ms; WS initial identifier CPU0.0302ms, queue1867ms. This change removes head-of-line blocking for that one cheap phase; it does not speed CoreADI computation or prove high-QPS capacity.

Only custom backend opts into transport.Dialogue.LightweightFirst. Rust Session begins at Identifier; its first receive validates an identifier and constructs a small Deferred<Device> holder, not a native VM. Transport consumes a local one-shot flag before calling Next. No JSON field, result name, retry or repeated identifier can restore it. All subsequent start/finish frames still require the same compute slots, VM budget/lease/start gates, deadlines and isolation. Other backends default to compute-gated.

Each server meter has a separate WSLight gate capped at min(8,max(1,initial GOMAXPROCS)). No unbounded bypass. It uses the same bounded queue wait, lifetime, message limit, text-only, IP/session admission, drain and response close codes. Counters ws_light_inflight/limit/rejected_total and matching service_ws_light_* metrics distinguish light refusal from compute-slot refusal. Compute slots are not increased; light work is still charged to sessions/connections. Graceful shutdown wakes and drains both gates.

No native/Rust/cryptographic algorithms, returned headers/state, guest execution budget, cache/invalidation, per-user VM ownership, compiler options or public access settings changed. Only local public fake engine fixtures permitted; no third-party traffic or business fixture replay.

Acceptance: identical occupied-slot synthetic input baseline first-frame1013 vs candidate first-frame200 followed by heavy1013; no VM starts, no counter leaks. Test cap/timeout/drain, repeated-first payload, defaults, malformed frame, session/IP limits, VM exhaustion and native error/deadline regression. Actual CoreADI end-to-end functional confirmation and real latency gain require a separately approved deployment; CPU speedup not claimed.

//! C-ABI wrapper around the macOS ADI backend for in-process use by qqtjs.
//! No networking here: the caller drives the provisioning session and feeds
//! identifier/adi_pb for headers.

use std::ffi::{CStr, CString, c_char, c_int, c_void};
use std::panic::{AssertUnwindSafe, catch_unwind};
use std::ptr;
use std::slice;
use std::sync::OnceLock;

use adi_macos::{
    Binary, Runtime,
    profile::{self, Span},
};
use anisette::protocol::{HeadersRequest, ServerMessage};
use anisette::session::{ProvisioningContext, Session};
use base64::Engine;
use base64::engine::general_purpose::STANDARD;

const DSID: i64 = -2;
const V3_FALLBACK: u64 = 50_660_608;

static BINARY: OnceLock<Binary> = OnceLock::new();

type BoxError = Box<dyn std::error::Error + Send + Sync>;

struct Device {
    runtime: Runtime,
    id: [u8; 16],
    pending: Option<u32>,
}

fn resolve_routing(
    client: Option<u64>,
    native: impl FnOnce() -> Result<u64, BoxError>,
) -> Result<u64, BoxError> {
    match client {
        Some(0) => Err("invalid client routing".into()),
        Some(v) => Ok(v),
        None => {
            let n = native()?;
            Ok(if n == 0 { V3_FALLBACK } else { n })
        }
    }
}

impl Device {
    fn open(id: [u8; 16], state: Option<&[u8]>) -> Result<Self, BoxError> {
        let binary = BINARY.get().ok_or("anisette not initialized")?;
        let runtime = match state {
            Some(s) => Runtime::restore(binary, id, s)?,
            None => {
                let mut r = {
                    let _s = Span::new(4);
                    Runtime::new(binary)?
                };
                {
                    let _s = Span::new(5);
                    r.boot()?;
                }
                r
            }
        };
        Ok(Self {
            runtime,
            id,
            pending: None,
        })
    }

    fn v3_headers(mut self) -> Result<serde_json::Value, BoxError> {
        let routing = {
            let _s = Span::new(6);
            resolve_routing(None, || Ok(self.runtime.routing(DSID)?))?
        };
        let (mid, otp) = {
            let _s = Span::new(7);
            self.runtime.request_otp(DSID)?
        };
        let _s = Span::new(8);
        Ok(serde_json::to_value(ServerMessage::Headers {
            otp: &STANDARD.encode(otp),
            machine_id: &STANDARD.encode(mid),
            routing: &routing.to_string(),
        })?)
    }
}

impl ProvisioningContext for Device {
    type Error = BoxError;

    fn start(&mut self, spim: &[u8]) -> Result<Vec<u8>, Self::Error> {
        if self.pending.is_some() {
            return Err("provisioning session already active".into());
        }
        let (cpim, session) = {
            let _s = Span::new(10);
            self.runtime.start_provisioning(DSID, spim)?
        };
        self.pending = Some(session);
        Ok(cpim)
    }

    fn finish(
        &mut self,
        ptm: &[u8],
        tk: &[u8],
        routing: Option<u64>,
    ) -> Result<Vec<u8>, Self::Error> {
        let session = self.pending.take().ok_or("no pending session")?;
        {
            let _s = Span::new(11);
            self.runtime.finish_provisioning(session, ptm, tk)?;
        }
        let routing = {
            let _s = Span::new(12);
            resolve_routing(routing, || Ok(self.runtime.routing(DSID)?))?
        };
        {
            let _s = Span::new(13);
            self.runtime.set_routing(DSID, routing)?;
        }
        let _s = Span::new(14);
        Ok(self.runtime.export_state(self.id)?)
    }

    fn cancel(&mut self) {
        if let Some(s) = self.pending.take() {
            let _ = self.runtime.cancel_provisioning(s);
        }
    }
}

impl Drop for Device {
    fn drop(&mut self) {
        self.cancel();
    }
}

fn cstr(s: String) -> *mut c_char {
    CString::new(s)
        .map(CString::into_raw)
        .unwrap_or(ptr::null_mut())
}

fn error_json(message: &str) -> String {
    serde_json::to_value(ServerMessage::GetHeadersError { message })
        .map(|v| v.to_string())
        .unwrap_or_else(|_| "{\"result\":\"GetHeadersError\"}".to_string())
}

#[no_mangle]
pub extern "C" fn anisette_init(path: *const c_char) -> c_int {
    catch_unwind(AssertUnwindSafe(|| {
        if path.is_null() {
            return -1;
        }
        let Ok(s) = (unsafe { CStr::from_ptr(path) }).to_str() else {
            return -2;
        };
        match Binary::open(std::path::Path::new(s)) {
            Ok(b) => {
                let _ = BINARY.set(b);
                0
            }
            Err(_) => -3,
        }
    }))
    .unwrap_or(-9)
}

#[no_mangle]
pub extern "C" fn anisette_free(p: *mut c_char) {
    if !p.is_null() {
        unsafe {
            drop(CString::from_raw(p));
        }
    }
}

#[no_mangle]
pub extern "C" fn anisette_client_info() -> *mut c_char {
    let p = adi_macos::PROFILE;
    let v = serde_json::json!({"client_info": p.client_info, "user_agent": p.user_agent});
    cstr(v.to_string())
}

#[no_mangle]
pub extern "C" fn anisette_headers(body: *const u8, len: usize) -> *mut c_char {
    let run = || {
        let out = catch_unwind(AssertUnwindSafe(|| {
            let bytes: &[u8] = if len == 0 || body.is_null() {
                &[]
            } else {
                unsafe { slice::from_raw_parts(body, len) }
            };
            let req: HeadersRequest = {
                let _s = Span::new(0);
                match serde_json::from_slice(bytes) {
                    Ok(r) => r,
                    Err(_) => return error_json("invalid request"),
                }
            };
            let (id, state) = {
                let _s = Span::new(1);
                match req.decode() {
                    Ok(v) => v,
                    Err(_) => return error_json("invalid identifier or state"),
                }
            };
            match Device::open(id.bytes(), Some(&state)) {
                Ok(d) => match d.v3_headers() {
                    Ok(v) => {
                        let _s = Span::new(9);
                        v.to_string()
                    }
                    Err(_) => error_json("state restoration or OTP generation failed"),
                },
                Err(_) => error_json("state restoration or OTP generation failed"),
            }
        }));
        cstr(out.unwrap_or_else(|_| error_json("internal error")))
    };
    #[cfg(feature = "packed-block-metadata")]
    {
        anisette::guest::with_block_metadata(accounting_policy(), run)
    }
    #[cfg(not(feature = "packed-block-metadata"))]
    {
        run()
    }
}

// Only this small holder survives the first exchange. The protocol validates the
// start message before calling start; no native allocation for malformed input.
struct Deferred<B: ProvisioningContext> {
    id: [u8; 16],
    open: fn([u8; 16]) -> Result<B, B::Error>,
    active: Option<B>,
    packed_policy: bool,
}

impl<B: ProvisioningContext> ProvisioningContext for Deferred<B> {
    type Error = B::Error;

    fn start(&mut self, input: &[u8]) -> Result<Vec<u8>, Self::Error> {
        let backend =
            anisette::guest::with_block_metadata(self.packed_policy, || (self.open)(self.id))?;
        let device = self.active.insert(backend);
        device.start(input)
    }

    fn finish(
        &mut self,
        ptm: &[u8],
        tk: &[u8],
        routing: Option<u64>,
    ) -> Result<Vec<u8>, Self::Error> {
        // Session only transitions to End after start succeeds.
        self.active
            .as_mut()
            .expect("finish before start")
            .finish(ptm, tk, routing)
    }

    fn cancel(&mut self) {
        if let Some(device) = self.active.as_mut() {
            device.cancel();
        }
    }
}

type WSDevice = Deferred<Device>;

pub struct SessionHandle {
    inner: Session<WSDevice>,
    packed_policy: bool,
}

#[no_mangle]
pub extern "C" fn anisette_session_new() -> *mut c_void {
    if BINARY.get().is_none() {
        return ptr::null_mut();
    }
    Box::into_raw(Box::new(SessionHandle {
        inner: Session::<WSDevice>::new(),
        packed_policy: accounting_policy(),
    })) as *mut c_void
}

// New Go code must not silently link an older archive that allocates before
// the admission check. Keep the old entry point for existing callers.
#[no_mangle]
pub extern "C" fn anisette_session_new_deferred() -> *mut c_void {
    anisette_session_new()
}

#[no_mangle]
pub extern "C" fn anisette_session_initial(_h: *mut c_void) -> *mut c_char {
    cstr(Session::<WSDevice>::initial_message().to_string())
}

#[no_mangle]
pub extern "C" fn anisette_session_step(
    h: *mut c_void,
    body: *const u8,
    len: usize,
) -> *mut c_char {
    if h.is_null() {
        return ptr::null_mut();
    }
    let out = catch_unwind(AssertUnwindSafe(|| {
        let handle = unsafe { &mut *(h as *mut SessionHandle) };
        let bytes: &[u8] = if len == 0 || body.is_null() {
            &[]
        } else {
            unsafe { slice::from_raw_parts(body, len) }
        };
        let policy = handle.packed_policy;
        handle.inner.receive::<_, ()>(bytes, |id| {
            Ok(WSDevice {
                id: id.bytes(),
                open: |id| Device::open(id, None),
                active: None,
                packed_policy: policy,
            })
        })
    }));
    match out {
        Ok(Some(v)) => {
            let _s = Span::new(9);
            cstr(v.to_string())
        }
        _ => ptr::null_mut(),
    }
}

#[no_mangle]
pub extern "C" fn anisette_session_closed(h: *mut c_void) -> c_int {
    if h.is_null() {
        return 1;
    }
    let handle = unsafe { &*(h as *const SessionHandle) };
    i32::from(handle.inner.is_closed())
}

#[no_mangle]
pub extern "C" fn anisette_session_free(h: *mut c_void) {
    if !h.is_null() {
        unsafe {
            drop(Box::from_raw(h as *mut SessionHandle));
        }
    }
}

#[cfg(test)]
mod lazy_tests {
    use super::*;
    use std::sync::atomic::{AtomicUsize, Ordering::SeqCst};

    static LIVE: AtomicUsize = AtomicUsize::new(0);
    static OPENS: AtomicUsize = AtomicUsize::new(0);
    static CANCELS: AtomicUsize = AtomicUsize::new(0);

    struct Fake;
    impl Drop for Fake {
        fn drop(&mut self) {
            LIVE.fetch_sub(1, SeqCst);
        }
    }
    impl ProvisioningContext for Fake {
        type Error = ();
        fn start(&mut self, _: &[u8]) -> Result<Vec<u8>, ()> {
            Ok(vec![1])
        }
        fn finish(&mut self, _: &[u8], _: &[u8], _: Option<u64>) -> Result<Vec<u8>, ()> {
            Ok(vec![1])
        }
        fn cancel(&mut self) {
            CANCELS.fetch_add(1, SeqCst);
        }
    }

    fn begin() -> Session<Deferred<Fake>> {
        let mut s = Session::new();
        let r = s
            .receive::<_, ()>(br#"{"identifier":"ABEiM0RVZneImaq7zN3u/w=="}"#, |id| {
                Ok(Deferred {
                    id: id.bytes(),
                    active: None,
                    packed_policy: false,
                    open: |_| {
                        OPENS.fetch_add(1, SeqCst);
                        LIVE.fetch_add(1, SeqCst);
                        Ok(Fake)
                    },
                })
            })
            .unwrap();
        assert_eq!(r["result"], "GiveStartProvisioningData");
        s
    }

    #[test]
    fn identifier_is_lightweight_and_backend_follows_pending_lifetime() {
        let mut sessions: Vec<_> = (0..1024).map(|_| begin()).collect();
        sessions[0]
            .receive::<_, ()>(b"{}", |_| unreachable!())
            .unwrap();
        assert!(sessions[0].is_closed());
        assert_eq!(OPENS.load(SeqCst), 0);
        println!("identifier=1024 invalid_start=1 opens=0");
        for s in &mut sessions[1..=2] {
            s.receive::<_, ()>(br#"{"spim":"cw=="}"#, |_| unreachable!())
                .unwrap();
        }
        assert_eq!(LIVE.load(SeqCst), 2);
        sessions[1]
            .receive::<_, ()>(br#"{"ptm":"cA==","tk":"dA=="}"#, |_| unreachable!())
            .unwrap();
        assert_eq!(LIVE.load(SeqCst), 1);
        sessions[2].timeout().unwrap();
        assert_eq!(LIVE.load(SeqCst), 0);
        assert_eq!(CANCELS.load(SeqCst), 1);
        assert_eq!(OPENS.load(SeqCst), 2);
        println!("start=2 after_finish=1 after_timeout=0 cancellations=1");
    }
}

// Profiling ABI v2: first16 words are durations; optional17th is ACTUAL
// accounting mode, not a duration. No input/result values are returned here.
#[cfg(feature = "packed-block-metadata-ab")]
static PROFILE_POLICY: std::sync::atomic::AtomicU64 = std::sync::atomic::AtomicU64::new(0);
fn accounting_policy() -> bool {
    if !cfg!(feature = "packed-block-metadata") {
        return false;
    }
    #[cfg(feature = "packed-block-metadata-ab")]
    {
        // Non-security deterministic mixing, solely to avoid periodic sample
        // alias. Not used for keys, OTPs, identities, authentication or fairness.
        let mut z = PROFILE_POLICY
            .fetch_add(1, std::sync::atomic::Ordering::Relaxed)
            .wrapping_add(0x9e3779b97f4a7c15);
        z = (z ^ (z >> 30)).wrapping_mul(0xbf58476d1ce4e5b9);
        z = (z ^ (z >> 27)).wrapping_mul(0x94d049bb133111eb);
        z ^= z >> 31;
        z & 1 != 0
    }
    #[cfg(not(feature = "packed-block-metadata-ab"))]
    {
        true
    }
}
#[no_mangle]
pub extern "C" fn anisette_profile_capabilities_v2() -> u32 {
    2 | if cfg!(feature = "stage-host-cpu") {
        0x400
    } else {
        0
    } | if cfg!(feature = "packed-block-metadata") {
        0x100
    } else {
        0
    } | if cfg!(feature = "packed-block-metadata-ab") {
        0x200
    } else {
        0
    }
}
fn profiled_call(out: *mut u64, count: usize, run: impl FnOnce() -> *mut c_char) -> *mut c_char {
    #[cfg(feature = "stage-host-cpu")]
    if !out.is_null() && count == profile::COUNT * 2 + 2 {
        anisette::guest::reset_block_metadata_mode();
        let (reply, values) = profile::capture_host_cpu(run);
        let mode = u64::from(anisette::guest::last_block_metadata_mode());
        // SAFETY: opt-in34word output is caller-owned, live, disjoint and writable.
        unsafe {
            ptr::copy_nonoverlapping(values.wall.as_ptr(), out, profile::COUNT);
            *out.add(profile::COUNT) = mode;
            ptr::copy_nonoverlapping(
                values.cpu.as_ptr(),
                out.add(profile::COUNT + 1),
                profile::COUNT,
            );
            *out.add(profile::COUNT * 2 + 1) = values.valid_mask;
        }
        return reply;
    }
    if out.is_null() || (count != profile::COUNT && count != profile::COUNT + 1) {
        return run();
    }
    anisette::guest::reset_block_metadata_mode();
    let (reply, values) = profile::capture(run);
    let mode = u64::from(anisette::guest::last_block_metadata_mode());
    // SAFETY: private unsafe exports require disjoint valid count16/17 storage.
    unsafe {
        ptr::copy_nonoverlapping(values.as_ptr(), out, profile::COUNT);
        if count == profile::COUNT + 1 {
            *out.add(profile::COUNT) = mode;
        }
    }
    reply
}
/// Generates unchanged response plus private numeric timing metadata.
///
/// # Safety
/// Non-null body references len readable bytes. When count is16 or17, out
/// references count writable u64s, disjoint from body and other live borrows.
/// With stage-host-cpu capability0x400, count34 has wall16/mode1/CPU16/valid-mask1.
/// Its entire34word storage must also be live, writable and disjoint.
#[no_mangle]
pub unsafe extern "C" fn anisette_headers_profiled(
    body: *const u8,
    len: usize,
    out: *mut u64,
    count: usize,
) -> *mut c_char {
    profiled_call(out, count, || anisette_headers(body, len))
}
/// Advances a session while reporting the ACTUAL mode of its existing VM.
///
/// # Safety
/// h is null or live/exclusively owned. Body/output meet headers_profiled bounds.
#[no_mangle]
pub unsafe extern "C" fn anisette_session_step_profiled(
    h: *mut c_void,
    body: *const u8,
    len: usize,
    out: *mut u64,
    count: usize,
) -> *mut c_char {
    profiled_call(out, count, || anisette_session_step(h, body, len))
}
#[cfg(test)]
mod profiling_tests {
    use super::*;
    #[test]
    fn invalid_input_profile_keeps_protocol_and_never_contains_payload() {
        let raw = b"{not-json:PRIVATE-INPUT}";
        let mut ns = [0; profile::COUNT];
        // SAFETY: arrays and input live throughout; all output regions are disjoint.
        unsafe {
            let normal = anisette_headers(raw.as_ptr(), raw.len());
            let traced =
                anisette_headers_profiled(raw.as_ptr(), raw.len(), ns.as_mut_ptr(), ns.len());
            assert_eq!(CStr::from_ptr(normal), CStr::from_ptr(traced));
            assert!(ns[0] > 0 && ns[15] >= ns[0]);
            assert!(ns[2..15].iter().all(|n| *n == 0));
            anisette_free(normal);
            anisette_free(traced);
            let mut guard = [123u64; profile::COUNT];
            let p = anisette_headers_profiled(raw.as_ptr(), raw.len(), guard.as_mut_ptr(), 1);
            assert_eq!(guard, [123; profile::COUNT]);
            anisette_free(p);
            assert!(
                anisette_session_step_profiled(
                    ptr::null_mut(),
                    raw.as_ptr(),
                    raw.len(),
                    guard.as_mut_ptr(),
                    guard.len()
                )
                .is_null()
            );
        }
    }
}

#[cfg(test)]
mod accounting_abi_tests {
    use super::*;
    #[test]
    fn v2_keeps_legacy_buffer_and_has_no_false_mode_for_invalid_input() {
        assert_eq!(anisette_profile_capabilities_v2() & 0xff, 2);
        let raw = b"not-json";
        let mut words = [77u64; profile::COUNT + 1];
        // SAFETY: distinct input and live writable17word array; no retained pointers.
        let p = unsafe {
            anisette_headers_profiled(raw.as_ptr(), raw.len(), words.as_mut_ptr(), words.len())
        };
        assert!(!p.is_null());
        assert_eq!(words[profile::COUNT], 0);
        assert!(words[0] > 0);
        anisette_free(p);
    }
    #[cfg(feature = "packed-block-metadata-ab")]
    #[test]
    fn ab_policy_does_not_alias_every_tenth_sample() {
        let modes: Vec<_> = (0..1000).map(|_| accounting_policy()).collect();
        let all = modes.iter().filter(|&&v| v).count();
        let sampled = modes.iter().step_by(10).filter(|&&v| v).count();
        assert!((350..650).contains(&all));
        assert!((25..75).contains(&sampled));
    }
}

#[cfg(all(test, feature = "stage-host-cpu"))]
mod host_cpu_abi_tests {
    use super::*;
    #[test]
    fn opt_in34_keeps_protocol_legacy_and_canary_words() {
        assert_ne!(anisette_profile_capabilities_v2() & 0x400, 0);
        let raw = b"synthetic-invalid-json";
        let mut words = [91u64; profile::COUNT * 2 + 4];
        // SAFETY: input readable; inner34words writable, disjoint; guard words outside.
        unsafe {
            let normal = anisette_headers(raw.as_ptr(), raw.len());
            let traced = anisette_headers_profiled(
                raw.as_ptr(),
                raw.len(),
                words.as_mut_ptr().add(1),
                profile::COUNT * 2 + 2,
            );
            assert_eq!(CStr::from_ptr(normal), CStr::from_ptr(traced));
            assert_eq!(words[0], 91);
            assert_eq!(words[profile::COUNT * 2 + 3], 91);
            assert!(words[1] > 0 && words[profile::COUNT] >= words[1]);
            assert_eq!(words[profile::COUNT + 1], 0);
            assert!(words[profile::COUNT * 2 + 2] < (1 << profile::COUNT));
            anisette_free(normal);
            anisette_free(traced);
        }
    }
}

#[cfg(all(test, not(feature = "stage-host-cpu")))]
mod host_cpu_feature_off_tests {
    use super::*;
    #[test]
    fn default34_is_unrecognized_and_leaves_buffer_untouched() {
        assert_eq!(anisette_profile_capabilities_v2() & 0x400, 0);
        let raw = b"synthetic-invalid-json";
        let mut words = [71u64; 34];
        // SAFETY: input and34wordoutput are live anddisjoint;legacycode must not write.
        unsafe {
            let normal = anisette_headers(raw.as_ptr(), raw.len());
            let p =
                anisette_headers_profiled(raw.as_ptr(), raw.len(), words.as_mut_ptr(), words.len());
            assert_eq!(CStr::from_ptr(normal), CStr::from_ptr(p));
            assert_eq!(words, [71; 34]);
            anisette_free(normal);
            anisette_free(p);
        }
    }
}

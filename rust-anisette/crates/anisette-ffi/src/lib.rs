//! C-ABI wrapper around the macOS ADI backend for in-process use by qqtjs.
//! No networking here: the caller drives the provisioning session and feeds
//! identifier/adi_pb for headers.

use std::ffi::{c_char, c_int, c_void, CStr, CString};
use std::panic::{catch_unwind, AssertUnwindSafe};
use std::ptr;
use std::slice;
use std::sync::OnceLock;

use adi_macos::{Binary, Runtime};
use anisette::protocol::{HeadersRequest, ServerMessage};
use anisette::session::{ProvisioningContext, Session};
use base64::engine::general_purpose::STANDARD;
use base64::Engine;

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
                let mut r = Runtime::new(binary)?;
                r.boot()?;
                r
            }
        };
        Ok(Self { runtime, id, pending: None })
    }

    fn v3_headers(mut self) -> Result<serde_json::Value, BoxError> {
        let routing = resolve_routing(None, || Ok(self.runtime.routing(DSID)?))?;
        let (mid, otp) = self.runtime.request_otp(DSID)?;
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
        let (cpim, session) = self.runtime.start_provisioning(DSID, spim)?;
        self.pending = Some(session);
        Ok(cpim)
    }

    fn finish(&mut self, ptm: &[u8], tk: &[u8], routing: Option<u64>) -> Result<Vec<u8>, Self::Error> {
        let session = self.pending.take().ok_or("no pending session")?;
        self.runtime.finish_provisioning(session, ptm, tk)?;
        let routing = resolve_routing(routing, || Ok(self.runtime.routing(DSID)?))?;
        self.runtime.set_routing(DSID, routing)?;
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
    CString::new(s).map(CString::into_raw).unwrap_or(ptr::null_mut())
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
    let out = catch_unwind(AssertUnwindSafe(|| {
        let bytes: &[u8] = if len == 0 || body.is_null() {
            &[]
        } else {
            unsafe { slice::from_raw_parts(body, len) }
        };
        let req: HeadersRequest = match serde_json::from_slice(bytes) {
            Ok(r) => r,
            Err(_) => return error_json("invalid request"),
        };
        let (id, state) = match req.decode() {
            Ok(v) => v,
            Err(_) => return error_json("invalid identifier or state"),
        };
        match Device::open(id.bytes(), Some(&state)) {
            Ok(d) => match d.v3_headers() {
                Ok(v) => v.to_string(),
                Err(_) => error_json("state restoration or OTP generation failed"),
            },
            Err(_) => error_json("state restoration or OTP generation failed"),
        }
    }));
    cstr(out.unwrap_or_else(|_| error_json("internal error")))
}

// Only this small holder survives the first exchange. The protocol validates the
// start message before calling start; no native allocation for malformed input.
struct Deferred<B: ProvisioningContext> {
    id: [u8; 16],
    open: fn([u8; 16]) -> Result<B, B::Error>,
    active: Option<B>,
}

impl<B: ProvisioningContext> ProvisioningContext for Deferred<B> {
    type Error = B::Error;

    fn start(&mut self, input: &[u8]) -> Result<Vec<u8>, Self::Error> {
        let device = self.active.insert((self.open)(self.id)?);
        device.start(input)
    }

    fn finish(&mut self, ptm: &[u8], tk: &[u8], routing: Option<u64>) -> Result<Vec<u8>, Self::Error> {
        // Session only transitions to End after start succeeds.
        self.active.as_mut().expect("finish before start").finish(ptm, tk, routing)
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
}

#[no_mangle]
pub extern "C" fn anisette_session_new() -> *mut c_void {
    if BINARY.get().is_none() {
        return ptr::null_mut();
    }
    Box::into_raw(Box::new(SessionHandle {
        inner: Session::<WSDevice>::new(),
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
pub extern "C" fn anisette_session_step(h: *mut c_void, body: *const u8, len: usize) -> *mut c_char {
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
        handle.inner.receive::<_, ()>(bytes, |id| {
            Ok(WSDevice {
                id: id.bytes(),
                open: |id| Device::open(id, None),
                active: None,
            })
        })
    }));
    match out {
        Ok(Some(v)) => cstr(v.to_string()),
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
        fn start(&mut self, _: &[u8]) -> Result<Vec<u8>, ()> { Ok(vec![1]) }
        fn finish(&mut self, _: &[u8], _: &[u8], _: Option<u64>) -> Result<Vec<u8>, ()> {
            Ok(vec![1])
        }
        fn cancel(&mut self) { CANCELS.fetch_add(1, SeqCst); }
    }

    fn begin() -> Session<Deferred<Fake>> {
        let mut s = Session::new();
        let r = s.receive::<_, ()>(br#"{"identifier":"ABEiM0RVZneImaq7zN3u/w=="}"#, |id| {
            Ok(Deferred { id: id.bytes(), active: None, open: |_| {
                OPENS.fetch_add(1, SeqCst);
                LIVE.fetch_add(1, SeqCst);
                Ok(Fake)
            }})
        }).unwrap();
        assert_eq!(r["result"], "GiveStartProvisioningData");
        s
    }

    #[test]
    fn identifier_is_lightweight_and_backend_follows_pending_lifetime() {
        let mut sessions: Vec<_> = (0..1024).map(|_| begin()).collect();
        sessions[0].receive::<_, ()>(b"{}", |_| unreachable!()).unwrap();
        assert!(sessions[0].is_closed());
        assert_eq!(OPENS.load(SeqCst), 0);
        println!("identifier=1024 invalid_start=1 opens=0");
        for s in &mut sessions[1..=2] {
            s.receive::<_, ()>(br#"{"spim":"cw=="}"#, |_| unreachable!()).unwrap();
        }
        assert_eq!(LIVE.load(SeqCst), 2);
        sessions[1].receive::<_, ()>(br#"{"ptm":"cA==","tk":"dA=="}"#, |_| unreachable!()).unwrap();
        assert_eq!(LIVE.load(SeqCst), 1);
        sessions[2].timeout().unwrap();
        assert_eq!(LIVE.load(SeqCst), 0);
        assert_eq!(CANCELS.load(SeqCst), 1);
        assert_eq!(OPENS.load(SeqCst), 2);
        println!("start=2 after_finish=1 after_timeout=0 cancellations=1");
    }
}

use crate::{BINARY_SHA256, Binary, Error, Runtime, filesystem::FileSystem};
use anisette::{guest::files, protocol::StateSnapshot};
use std::collections::BTreeMap;

const PROVIDER: &str = "macos-adid";
const ROOT: &str = "/var/db/fpsd/adi/";

fn filesystem(files: BTreeMap<String, String>) -> Result<FileSystem, Error> {
    let valid_path = |p: &str| FileSystem::valid_path(p) && p.starts_with(ROOT);
    files::restore(files, valid_path, |fs: &mut FileSystem, path, bytes| {
        let fd = fs.open(path, 0x202).map_err(|_| "invalid state file")?;
        fs.write(fd, bytes)
            .map_err(|_| "state file exceeds limit")?;
        fs.close(fd).map_err(|_| "state close failed".into())
    })
}

impl Runtime {
    /// Exports the device state for later restoration.
    ///
    /// # Errors
    /// Returns an error if the runtime is poisoned, serialization fails, or the snapshot exceeds the state limit.
    pub fn export_state(&self, identifier: [u8; 16]) -> Result<Vec<u8>, Error> {
        self.cpu.get_data().ensure_usable()?;
        let data = &self.cpu.get_data().os;
        let files = files::snapshot(&data.fs.files, ROOT);
        StateSnapshot::encode(PROVIDER, BINARY_SHA256, identifier, data.host_uuid, files)
            .map_err(Error::Execution)
    }
    /// Restores a device from a backend-specific state snapshot.
    ///
    /// # Errors
    /// Returns an error for invalid state size, identity, version, binary hash, or files, or if backend initialization fails.
    pub fn restore(binary: &Binary, identifier: [u8; 16], bytes: &[u8]) -> Result<Self, Error> {
        let state = {
            let _s = crate::profile::Span::new(2);
            StateSnapshot::decode(bytes, PROVIDER, BINARY_SHA256, identifier)?
        };
        let fs = {
            let _s = crate::profile::Span::new(3);
            filesystem(state.files)?
        };
        let mut runtime = {
            let _s = crate::profile::Span::new(4);
            Self::new(binary)?
        };
        runtime.cpu.get_data_mut().os.host_uuid = state.host_uuid;
        runtime.cpu.get_data_mut().os.fs = fs;
        {
            let _s = crate::profile::Span::new(5);
            runtime.boot()?;
        }
        Ok(runtime)
    }
}
#[cfg(test)]
mod tests {
    use super::{BINARY_SHA256, BTreeMap, PROVIDER, StateSnapshot, filesystem};
    use base64::{Engine as _, engine::general_purpose::STANDARD};
    #[test]
    fn rejects_wrong_identity_backend_version_and_paths() {
        let bytes =
            StateSnapshot::encode(PROVIDER, BINARY_SHA256, [1; 16], [2; 16], BTreeMap::new())
                .unwrap();
        assert!(StateSnapshot::decode(&bytes, PROVIDER, BINARY_SHA256, [0; 16]).is_err());
        assert!(StateSnapshot::decode(&bytes, "android", BINARY_SHA256, [1; 16]).is_err());
        let mut state: StateSnapshot = serde_json::from_slice(&bytes).unwrap();
        state.version = 2;
        assert!(
            StateSnapshot::decode(
                &serde_json::to_vec(&state).unwrap(),
                PROVIDER,
                BINARY_SHA256,
                [1; 16],
            )
            .is_err()
        );
        let reject_path = |path: &str| {
            let files = BTreeMap::from([(path.into(), "AA==".into())]);
            assert!(matches!(
                filesystem(files),
                Err(super::Error::Execution("invalid state path"))
            ));
        };
        reject_path("/etc/passwd");
        reject_path("/var/db/fpsd/adi/../x");
        reject_path("/var/db/fpsd/adi//x");
    }
    #[test]
    fn opaque_bytes_roundtrip_and_file_limits() {
        let mut files = BTreeMap::from([(
            "/var/db/fpsd/adi/test".into(),
            STANDARD.encode([0, 255, 0, 128]),
        )]);
        let encoded =
            StateSnapshot::encode(PROVIDER, BINARY_SHA256, [1; 16], [2; 16], files.clone())
                .unwrap();
        let parsed = StateSnapshot::decode(&encoded, PROVIDER, BINARY_SHA256, [1; 16]).unwrap();
        let restored = filesystem(parsed.files).unwrap();
        assert_eq!(restored.files["/var/db/fpsd/adi/test"], [0, 255, 0, 128]);
        // The virtual setup marker outside the ADI directory must stay out of the snapshot.
        assert_eq!(super::files::snapshot(&restored.files, super::ROOT), files);
        files.insert(
            "/var/db/fpsd/adi/large".into(),
            STANDARD.encode(vec![0; 1024 * 1024 + 1]),
        );
        assert!(filesystem(files).is_err());
    }
}

// Opt-in local profiling only. Never logs identity, state, routing, MID or OTP.
#[cfg(test)]
mod authorized_local_profile {
    use super::*;
    use anisette::protocol::HeadersRequest;
    use std::{path::Path, time::Instant};

    #[test]
    #[ignore = "requires explicit authorized local fixture and pinned binary"]
    fn phase_profile() {
        let path = std::env::var("QQTJS_PROFILE_FIXTURE").expect("local fixture path required");
        let bin = std::env::var("QQTJS_PROFILE_BINARY").expect("local binary path required");
        let metadata = std::fs::metadata(&path).expect("local fixture unavailable");
        assert!(metadata.is_file() && metadata.len() <= 256 * 1024);
        let raw = std::fs::read(path).expect("local fixture read failed");
        let binary = Binary::open(Path::new(&bin)).expect("pinned binary unavailable");
        let started = Instant::now();
        let ms = |d: std::time::Duration| d.as_secs_f64() * 1000.0;
        for iteration in 0..4 {
            if started.elapsed().as_secs() >= 45 {
                break;
            }
            let t0 = Instant::now();
            let req: HeadersRequest =
                serde_json::from_slice(&raw).expect("invalid local fixture JSON");
            let (id, bytes) = req.decode().expect("invalid local fixture shape");
            let id = id.bytes();
            let t1 = Instant::now();
            let state = StateSnapshot::decode(&bytes, PROVIDER, BINARY_SHA256, id)
                .expect("invalid local fixture state");
            let fs = filesystem(state.files).expect("invalid local state files");
            let t2 = Instant::now();
            let mut runtime = Runtime::new(&binary).expect("runtime create failed");
            runtime.cpu.get_data_mut().os.host_uuid = state.host_uuid;
            runtime.cpu.get_data_mut().os.fs = fs;
            let t3 = Instant::now();
            runtime.boot().expect("runtime boot failed");
            let t4 = Instant::now();
            let routing_ok = runtime.routing(-2).is_ok();
            let t5 = Instant::now();
            let result = if routing_ok && runtime.request_otp(-2).is_ok() {
                "Headers"
            } else {
                "GetHeadersError"
            };
            let t6 = Instant::now();
            drop(runtime);
            let t7 = Instant::now();
            println!(
                "NATIVE_PHASE {}",
                serde_json::json!({"iteration":iteration,"result":result,"decode_ms":ms(t1-t0),"state_ms":ms(t2-t1),"new_ms":ms(t3-t2),"boot_ms":ms(t4-t3),"routing_ms":ms(t5-t4),"operation_ms":ms(t6-t5),"drop_ms":ms(t7-t6),"total_ms":ms(t7-t0)})
            );
        }
    }
}

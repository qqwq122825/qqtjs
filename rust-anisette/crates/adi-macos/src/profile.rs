//! Opt-in, synchronous numeric timing only; no caller data or guest changes.
use std::{cell::RefCell, time::Instant};
pub const COUNT: usize = 16;
#[derive(Default)]
struct Active {
    wall: [u64; COUNT],
    cpu: [u64; COUNT],
    valid: u64,
    failed: u64,
    host_cpu: bool,
}
thread_local! { static ACTIVE: RefCell<Option<Active>> = const { RefCell::new(None) }; }

// CLOCK_THREAD_CPUTIME_ID is Linux3, as in the existing Go unix clock reader.
// Deliberately no fallback to process CPU or realtime: unavailable stays invalid.
#[cfg(all(feature = "stage-host-cpu", target_os = "linux"))]
fn thread_cpu_ns() -> Option<u64> {
    use std::ffi::{c_int, c_long};
    #[repr(C)]
    struct Timespec {
        sec: c_long,
        nsec: c_long,
    }
    unsafe extern "C" {
        fn clock_gettime(clock: c_int, out: *mut Timespec) -> c_int;
    }
    let mut ts = Timespec { sec: 0, nsec: 0 };
    // SAFETY: Linux libc receives one live, aligned writable timespec; no pointers retained.
    if unsafe { clock_gettime(3, &mut ts) } != 0
        || ts.sec < 0
        || !(0..1_000_000_000).contains(&ts.nsec)
    {
        return None;
    }
    u64::try_from(ts.sec)
        .ok()?
        .checked_mul(1_000_000_000)?
        .checked_add(u64::try_from(ts.nsec).ok()?)
}
#[cfg(not(all(feature = "stage-host-cpu", target_os = "linux")))]
fn thread_cpu_ns() -> Option<u64> {
    None
}
fn delta(before: Option<u64>, after: Option<u64>) -> Option<u64> {
    after?.checked_sub(before?)
}
fn add_cpu(a: &mut Active, slot: usize, elapsed: Option<u64>) {
    if let Some(ns) = elapsed {
        a.cpu[slot] = a.cpu[slot].saturating_add(ns);
        a.valid |= 1 << slot;
    } else {
        a.failed |= 1 << slot;
    }
}
pub struct Span {
    slot: usize,
    started: Option<Instant>,
    cpu: Option<u64>,
    host_cpu: bool,
}
impl Span {
    #[must_use]
    pub fn new(slot: usize) -> Self {
        let (enabled, host_cpu) = ACTIVE.with(|v| {
            let v = v.borrow();
            (
                slot < COUNT && v.is_some(),
                slot < COUNT && v.as_ref().is_some_and(|a| a.host_cpu),
            )
        });
        let cpu = if host_cpu { thread_cpu_ns() } else { None };
        Self {
            slot,
            started: enabled.then(Instant::now),
            cpu,
            host_cpu,
        }
    }
}
impl Drop for Span {
    fn drop(&mut self) {
        if let Some(t) = self.started {
            let wall = u64::try_from(t.elapsed().as_nanos()).unwrap_or(u64::MAX);
            let cpu = if self.host_cpu {
                delta(self.cpu, thread_cpu_ns())
            } else {
                None
            };
            ACTIVE.with(|v| {
                if let Some(a) = v.borrow_mut().as_mut() {
                    a.wall[self.slot] = a.wall[self.slot].saturating_add(wall);
                    if self.host_cpu {
                        add_cpu(a, self.slot, cpu);
                    }
                }
            });
        }
    }
}
struct Reset;
impl Drop for Reset {
    fn drop(&mut self) {
        ACTIVE.with(|a| {
            a.borrow_mut().take();
        });
    }
}
/// Fixed numeric metadata; mask distinguishes unavailable/unvisited from a valid0.
#[derive(Default)]
pub struct HostCapture {
    pub wall: [u64; COUNT],
    pub cpu: [u64; COUNT],
    pub valid_mask: u64,
}
fn capture_inner<T>(host_cpu: bool, f: impl FnOnce() -> T) -> (T, HostCapture) {
    if ACTIVE.with(|a| a.borrow().is_some()) {
        return (f(), HostCapture::default());
    }
    ACTIVE.with(|a| {
        *a.borrow_mut() = Some(Active {
            host_cpu,
            ..Active::default()
        })
    });
    let reset = Reset;
    let cpu = if host_cpu { thread_cpu_ns() } else { None };
    let started = Instant::now();
    let out = f();
    let wall = u64::try_from(started.elapsed().as_nanos()).unwrap_or(u64::MAX);
    let total_cpu = if host_cpu {
        delta(cpu, thread_cpu_ns())
    } else {
        None
    };
    let mut a = ACTIVE.with(|a| a.borrow_mut().take().unwrap_or_default());
    a.wall[15] = wall;
    if host_cpu {
        add_cpu(&mut a, 15, total_cpu);
    }
    let mask = a.valid & !a.failed;
    for i in 0..COUNT {
        if mask & (1 << i) == 0 {
            a.cpu[i] = 0;
        }
    }
    drop(reset);
    (
        out,
        HostCapture {
            wall: a.wall,
            cpu: a.cpu,
            valid_mask: mask,
        },
    )
}
/// Legacy capture performs no CPU clock reads. Nested captures keep the outer capture.
pub fn capture<T>(f: impl FnOnce() -> T) -> (T, [u64; COUNT]) {
    let (out, v) = capture_inner(false, f);
    (out, v.wall)
}
#[cfg(feature = "stage-host-cpu")]
pub fn capture_host_cpu<T>(f: impl FnOnce() -> T) -> (T, HostCapture) {
    capture_inner(true, f)
}
#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn legacy_scope_nested_unwind_and_thread_isolation() {
        let (_, v) = capture(|| {
            let _s = Span::new(2);
            std::thread::sleep(std::time::Duration::from_millis(1));
            std::thread::spawn(|| assert!(ACTIVE.with(|a| a.borrow().is_none())))
                .join()
                .unwrap();
            let (_, nested) = capture(|| {
                let _s = Span::new(1);
            });
            assert_eq!(nested, [0; COUNT]);
        });
        assert!(v[2] > 0 && v[15] >= v[2]);
        let _s = Span::new(99);
        assert!(ACTIVE.with(|a| a.borrow().is_none()));
        let _ = std::panic::catch_unwind(|| capture(|| panic!("synthetic")));
        assert!(ACTIVE.with(|a| a.borrow().is_none()));
    }
    #[test]
    fn missing_or_backwards_clock_invalidates_not_zero_cpu() {
        assert_eq!(delta(Some(2), Some(1)), None);
        assert_eq!(delta(None, Some(3)), None);
        let mut a = Active::default();
        add_cpu(&mut a, 2, Some(5));
        add_cpu(&mut a, 2, None);
        assert_eq!(a.valid & !a.failed & (1 << 2), 0);
    }
    #[cfg(feature = "stage-host-cpu")]
    #[test]
    fn host_cpu_numeric_capture_does_not_change_value() {
        let (out, v) = capture_host_cpu(|| {
            let _s = Span::new(6);
            12345
        });
        assert_eq!(out, 12345);
        assert!(v.wall[6] > 0 && v.wall[15] >= v.wall[6]);
        #[cfg(target_os = "linux")]
        assert_eq!(v.valid_mask & ((1 << 6) | (1 << 15)), (1 << 6) | (1 << 15));
        #[cfg(not(target_os = "linux"))]
        {
            assert_eq!(v.valid_mask, 0);
            assert_eq!(v.cpu, [0; COUNT]);
        }
    }
    #[cfg(all(feature = "stage-host-cpu", target_os = "linux"))]
    #[test]
    fn sleep_and_public_integer_loop_have_distinct_cpu_wall() {
        let (_, sleep) = capture_host_cpu(|| {
            let _s = Span::new(6);
            std::thread::sleep(std::time::Duration::from_millis(30));
        });
        assert!(sleep.wall[6] >= 20_000_000 && sleep.cpu[6] < sleep.wall[6]);
        let (_, busy) = capture_host_cpu(|| {
            let _s = Span::new(7);
            let until = Instant::now() + std::time::Duration::from_millis(20);
            let mut n = 1u64;
            while Instant::now() < until {
                n = std::hint::black_box(n.wrapping_mul(17).wrapping_add(3));
            }
            std::hint::black_box(n)
        });
        assert!(busy.cpu[7] > 0 && busy.valid_mask & (1 << 7) != 0);
    }
}

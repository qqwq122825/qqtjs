//! Opt-in, synchronous thread-local timing only; never stores caller data.
use std::{cell::RefCell, time::Instant};
pub const COUNT: usize = 16;
thread_local! { static ACTIVE: RefCell<Option<[u64; COUNT]>> = const { RefCell::new(None) }; }

pub struct Span {
    slot: usize,
    started: Option<Instant>,
}
impl Span {
    #[must_use]
    pub fn new(slot: usize) -> Self {
        let enabled = slot < COUNT && ACTIVE.with(|a| a.borrow().is_some());
        Self {
            slot,
            started: enabled.then(Instant::now),
        }
    }
}
impl Drop for Span {
    fn drop(&mut self) {
        if let Some(t) = self.started {
            let ns = u64::try_from(t.elapsed().as_nanos()).unwrap_or(u64::MAX);
            ACTIVE.with(|a| {
                if let Some(v) = a.borrow_mut().as_mut() {
                    v[self.slot] = v[self.slot].saturating_add(ns);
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
/// The caller executes synchronously on this thread. Nested captures keep the
/// outer capture intact. No device values, strings, locks or output are retained.
pub fn capture<T>(f: impl FnOnce() -> T) -> (T, [u64; COUNT]) {
    if ACTIVE.with(|a| a.borrow().is_some()) {
        return (f(), [0; COUNT]);
    }
    ACTIVE.with(|a| *a.borrow_mut() = Some([0; COUNT]));
    let reset = Reset;
    let started = Instant::now();
    let out = f();
    let mut values = ACTIVE.with(|a| a.borrow_mut().take().unwrap_or([0; COUNT]));
    values[15] = u64::try_from(started.elapsed().as_nanos()).unwrap_or(u64::MAX);
    drop(reset);
    (out, values)
}
#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn capture_is_bounded_scoped_and_thread_local() {
        let (_, v) = capture(|| {
            let _s = Span::new(2);
            std::thread::sleep(std::time::Duration::from_millis(1));
            std::thread::spawn(|| assert!(ACTIVE.with(|a| a.borrow().is_none())))
                .join()
                .unwrap();
        });
        assert!(v[2] > 0 && v[15] >= v[2]);
        assert!(
            v.iter()
                .enumerate()
                .all(|(i, n)| i == 2 || i == 15 || *n == 0)
        );
        let _s = Span::new(99);
        assert!(ACTIVE.with(|a| a.borrow().is_none()));
        let _ = std::panic::catch_unwind(|| capture(|| panic!("synthetic")));
        assert!(ACTIVE.with(|a| a.borrow().is_none()));
        let (_, outer) = capture(|| {
            let (_, inner) = capture(|| {
                let _s = Span::new(1);
                std::thread::sleep(std::time::Duration::from_millis(1));
            });
            assert_eq!(inner, [0; COUNT]);
        });
        assert!(outer[1] > 0);
    }
}

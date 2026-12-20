// No pointers, memory allocation, networking or additional runtime service.
#![no_std]

#[panic_handler]
fn panic(_: &core::panic::PanicInfo) -> ! {
    loop { core::hint::spin_loop() }
}

#[no_mangle]
pub extern "C" fn work_block(x: u32, y: u32, start: u32, end: u32) -> u64 {
    const M: u64 = 1_000_000_007;
    let (mut a, mut b) = (x as u64, y as u64);
    for i in start..end {
        a = (1_664_525 * a + b + 1_013_904_223) % M;
        b = (22_695_477 * b + a + i as u64 + 1) % M;
    }
    (a << 32) | b
}

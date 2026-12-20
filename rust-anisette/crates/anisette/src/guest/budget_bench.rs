//! Isolates bookkeeping overhead on fixed, non-cryptographic x86 loop code.
//! Known-count control is valid ONLY for this immutable test vector, not a
//! production cache/optimization. Every variant retains 5s and 50M limits.
use super::*;
use unicorn_engine::RegisterX86 as Reg;
const CODE: u64 = 0x1000;
const STACK: u64 = 0x800000;
const LOOPS: usize = 1_000_000;
const NOPS: usize = 16;
#[derive(Default)]
struct BenchGuest {
    blocks: u64,
    queries: u64,
    charged: usize,
}
#[derive(Debug)]
struct BenchError(String);
impl fmt::Display for BenchError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(&self.0)
    }
}
impl From<uc_error> for BenchError {
    fn from(e: uc_error) -> Self {
        Self(format!("{e:?}"))
    }
}
impl From<MemoryError> for BenchError {
    fn from(e: MemoryError) -> Self {
        Self(e.as_str().into())
    }
}
impl From<&'static str> for BenchError {
    fn from(e: &'static str) -> Self {
        Self(e.into())
    }
}
impl Guest for BenchGuest {
    type Error = BenchError;
    type Reg = Reg;
    const CPU: (Arch, Mode) = (Arch::X86, Mode::MODE_64);
    const HEAP: u64 = 0x1000_0000;
    const ARGS: &'static [Reg] = &[Reg::RDI];
    const RESULT: Reg = Reg::RAX;
    const PC: Reg = Reg::RIP;
    const RETURN: u64 = 0x5000;
    const RET: &'static [u8] = &[0xc3];
    fn stack(cpu: &mut Cpu<'_, Self>) -> Result<(), uc_error> {
        let sp = STACK + 4096 - 8;
        cpu.mem_write(sp, &Self::RETURN.to_le_bytes())?;
        cpu.reg_write(Reg::RSP, sp)
    }
}
#[derive(Clone, Copy, Debug)]
enum Variant {
    ProductionQuery,
    #[cfg(feature = "packed-block-metadata")]
    PackedProduction,
    SyntheticKnownCount,
    BuiltinInstructionCap,
}
fn known_count(cpu: &mut Cpu<'_, BenchGuest>, pc: u64, size: u32) -> Result<(), BenchError> {
    let remaining = match cpu.get_data().status {
        Status::Running(0) => return Err(BenchGuest::BUDGET_ERROR.into()),
        Status::Running(n) => n,
        _ => return Ok(()),
    };
    // ONLY this fixed loop: 16 NOP + DEC EDI + JNZ, then MOV EAX,42 + RET.
    let n = match (pc, size) {
        (CODE, 20) => 18,
        (x, 6) if x == CODE + 20 => 2,
        _ => return Err("synthetic block layout changed".into()),
    };
    if let Some(left) = remaining.checked_sub(n) {
        cpu.get_data_mut().status = Status::Running(left)
    } else {
        cpu.get_data_mut().status = Status::Tail(remaining);
        cpu.emu_stop()?;
    }
    Ok(())
}
fn machine(variant: Variant) -> Cpu<'static, BenchGuest> {
    let state = State {
        os: BenchGuest::default(),
        heap: Heap::new(BenchGuest::HEAP, HEAP_SIZE).unwrap(),
        status: Status::Ready,
        #[cfg(feature = "packed-block-metadata")]
        packed_metadata: matches!(variant, Variant::PackedProduction),
    };
    let mut cpu = Unicorn::new_with_data(Arch::X86, Mode::MODE_64, state).unwrap();
    #[cfg(feature = "packed-block-metadata")]
    if matches!(variant, Variant::PackedProduction) {
        enable_packed_block_metadata(&mut cpu).unwrap();
    }
    cpu.mem_map(BenchGuest::RETURN, 4096, Prot::READ | Prot::EXEC)
        .unwrap();
    cpu.mem_map(STACK, 4096, Prot::READ | Prot::WRITE).unwrap();
    cpu.mem_map(CODE, 4096, Prot::READ | Prot::WRITE).unwrap();
    let mut code = vec![0x90; NOPS];
    code.extend_from_slice(&[0xff, 0xcf, 0x75, 0xec, 0xb8, 42, 0, 0, 0, 0xc3]);
    cpu.mem_write(CODE, &code).unwrap();
    cpu.mem_protect(CODE, 4096, Prot::READ | Prot::EXEC)
        .unwrap();
    if !matches!(variant, Variant::BuiltinInstructionCap) {
        cpu.add_block_hook(
            1,
            0,
            hook::<BenchGuest>(move |cpu, pc, size| {
                cpu.get_data_mut().os.blocks += 1;
                let before = match cpu.get_data().status {
                    Status::Running(n) => n,
                    _ => 0,
                };
                let result = match variant {
                    Variant::ProductionQuery => {
                        cpu.get_data_mut().os.queries += 1;
                        charge_block(cpu, pc, size)
                    }
                    Variant::SyntheticKnownCount => known_count(cpu, pc, size),
                    #[cfg(feature = "packed-block-metadata")]
                    Variant::PackedProduction => charge_block(cpu, pc, size),
                    Variant::BuiltinInstructionCap => unreachable!(),
                };
                if let Status::Running(left) = cpu.get_data().status {
                    cpu.get_data_mut().os.charged += before.saturating_sub(left);
                }
                result
            }),
        )
        .unwrap();
    }
    cpu
}
fn execute(cpu: &mut Cpu<'_, BenchGuest>, variant: Variant) -> u64 {
    if !matches!(variant, Variant::BuiltinInstructionCap) {
        return invoke(cpu, CODE, &[LOOPS as u64], Stop::Return).unwrap();
    }
    cpu.get_data().ensure_usable().unwrap();
    cpu.get_data_mut().status = Status::Running(INSTRUCTIONS);
    cpu.reg_write(Reg::RDI, LOOPS as u64).unwrap();
    BenchGuest::stack(cpu).unwrap();
    // The independent control uses Unicorn's own hard instruction cap, not an
    // unbounded/no-accounting production path. A timeout/incomplete call poisons it.
    let result = cpu.emu_start(CODE, BenchGuest::RETURN, TIMEOUT_US, INSTRUCTIONS);
    cpu.get_data_mut().status = Status::Poisoned;
    result.unwrap();
    assert_eq!(cpu.reg_read(Reg::RIP).unwrap(), BenchGuest::RETURN);
    cpu.get_data_mut().status = Status::Ready;
    cpu.reg_read(Reg::RAX).unwrap()
}
#[cfg(any(target_os = "linux", target_os = "macos"))]
fn thread_cpu_ns() -> Option<u64> {
    let mut ts = libc::timespec {
        tv_sec: 0,
        tv_nsec: 0,
    };
    // SAFETY: ts is valid writable storage; no input or emulator state is read.
    if unsafe { libc::clock_gettime(libc::CLOCK_THREAD_CPUTIME_ID, &mut ts) } != 0
        || ts.tv_sec < 0
        || ts.tv_nsec < 0
    {
        return None;
    }
    Some(ts.tv_sec as u64 * 1_000_000_000 + ts.tv_nsec as u64)
}
#[cfg(not(any(target_os = "linux", target_os = "macos")))]
fn thread_cpu_ns() -> Option<u64> {
    None
}
#[test]
#[ignore = "explicit bounded synthetic benchmark; no production/device fixture"]
fn synthetic_bookkeeping_cost() {
    let all = Instant::now();
    for variant in [
        Variant::ProductionQuery,
        #[cfg(feature = "packed-block-metadata")]
        Variant::PackedProduction,
        Variant::SyntheticKnownCount,
        Variant::BuiltinInstructionCap,
    ] {
        let mut cpu = machine(variant);
        for round in 0..7 {
            assert!(
                all.elapsed().as_secs() < 45,
                "external synthetic benchmark budget"
            );
            let cpu_before = thread_cpu_ns();
            let before = Instant::now();
            let result = execute(&mut cpu, variant);
            let wall = before.elapsed();
            let cpu_ns = cpu_before
                .zip(thread_cpu_ns())
                .and_then(|(a, b)| b.checked_sub(a));
            assert_eq!(result, 42);
            assert_eq!(cpu.reg_read(Reg::RDI).unwrap(), 0);
            let block_count = cpu.get_data().os.blocks;
            let queries = cpu.get_data().os.queries;
            if !matches!(variant, Variant::BuiltinInstructionCap) {
                assert_eq!(cpu.get_data().os.charged, LOOPS * 18 + 2);
            }
            if !matches!(variant, Variant::BuiltinInstructionCap) {
                assert_eq!(block_count, (LOOPS + 1) as u64)
            }
            println!(
                "BOOKKEEPING_BENCH {}",
                serde_json::json!({"variant":format!("{variant:?}"),"round":round,"cold":round==0,"loops":LOOPS,"guest_instructions":LOOPS*18+2,"blocks":block_count,"metadata_queries":queries,"wall_ms":wall.as_secs_f64()*1000.0,"thread_cpu_ms":cpu_ns.map(|n|n as f64/1_000_000.0),"result":result,"hard_instruction_limit":INSTRUCTIONS,"hard_timeout_us":TIMEOUT_US,"synthetic_only":true})
            );
            cpu.get_data_mut().os.blocks = 0;
            cpu.get_data_mut().os.queries = 0;
            cpu.get_data_mut().os.charged = 0;
        }
    }
}

fn rewrite_observations(variant: Variant) -> Vec<(u64, usize)> {
    let mut cpu = machine(variant);
    let mut a = vec![0x90; 11];
    a.push(0xc3);
    let b = [0x48, 0xb8, 99, 0, 0, 0, 0, 0, 0, 0, 0x90, 0xc3];
    cpu.mem_write(CODE, &a).unwrap();
    cpu.ctl_flush_tb().unwrap();
    let mut values = Vec::new();
    for (code, flush) in [
        (&a[..], true),
        (&b[..], false),
        (&b[..], true),
        (&a[..], true),
    ] {
        cpu.mem_write(CODE, code).unwrap();
        if flush {
            cpu.ctl_flush_tb().unwrap();
        }
        cpu.reg_write(Reg::RAX, 42).unwrap();
        cpu.get_data_mut().os.charged = 0;
        let value = invoke(&mut cpu, CODE, &[], Stop::Return).unwrap();
        values.push((value, cpu.get_data().os.charged));
    }
    assert_eq!(values[0], (42, 12));
    assert_eq!(values[2], (99, 3));
    assert_eq!(values[3], (42, 12));
    values
}
#[test]
fn upstream_code_rewrite_requires_explicit_invalidation() {
    let values = rewrite_observations(Variant::ProductionQuery);
    println!("HOST_WRITE_BASELINE {:?}", values);
}
#[cfg(feature = "packed-block-metadata")]
#[test]
fn packed_metadata_follows_same_size_code_rewrite_and_flush() {
    assert_eq!(
        rewrite_observations(Variant::PackedProduction),
        rewrite_observations(Variant::ProductionQuery)
    );
}
#[cfg(feature = "packed-block-metadata")]
#[test]
fn packed_metadata_guest_code_write_preserves_budget_accounting() {
    fn run(variant: Variant) -> (u64, usize) {
        let mut cpu = machine(variant);
        cpu.mem_protect(CODE, 4096, Prot::ALL).unwrap();
        let target = CODE + 0x100;
        let patcher = CODE + 0x200;
        let source = CODE + 0x300;
        let mut old = vec![0x90; 11];
        old.push(0xc3);
        let new = [0x48, 0xb8, 99, 0, 0, 0, 0, 0, 0, 0, 0x90, 0xc3];
        cpu.mem_write(target, &old).unwrap();
        cpu.mem_write(source, &new).unwrap();
        let displacement = (target as i64 - (patcher + 7) as i64) as i32;
        let mut writer = vec![0xf3, 0xa4, 0xe9];
        writer.extend_from_slice(&displacement.to_le_bytes());
        cpu.mem_write(patcher, &writer).unwrap();
        cpu.ctl_flush_tb().unwrap();
        cpu.reg_write(Reg::RAX, 42).unwrap();
        assert_eq!(invoke(&mut cpu, target, &[], Stop::Return).unwrap(), 42);
        cpu.reg_write(Reg::RDI, target).unwrap();
        cpu.reg_write(Reg::RSI, source).unwrap();
        cpu.reg_write(Reg::RCX, 12).unwrap();
        cpu.get_data_mut().os.charged = 0;
        // invoke sets only RDI according to BenchGuest ABI; preserve RSI/RCX.
        let value = invoke(&mut cpu, patcher, &[target], Stop::Return).unwrap();
        assert_eq!(value, 99);
        assert_eq!(read::<12>(&cpu, target).unwrap(), new);
        (value, cpu.get_data().os.charged)
    }
    assert_eq!(
        run(Variant::PackedProduction),
        run(Variant::ProductionQuery)
    );
}
#[cfg(feature = "packed-block-metadata")]
#[test]
fn packed_metadata_multiple_hooks_and_late_enable_rejection() {
    use std::{cell::RefCell, rc::Rc};
    let mut cpu = machine(Variant::PackedProduction);
    // Switching ABI after initialization is never allowed.
    assert!(enable_packed_block_metadata(&mut cpu).is_err());
    let seen = Rc::new(RefCell::new(Vec::new()));
    let copy = Rc::clone(&seen);
    cpu.add_block_hook(1, 0, move |_, pc, word| {
        if copy.borrow().len() < 3 {
            copy.borrow_mut().push((pc, word & 0xffff, word >> 16));
        }
    })
    .unwrap();
    assert_eq!(execute(&mut cpu, Variant::PackedProduction), 42);
    assert!(
        seen.borrow()
            .iter()
            .all(|&(pc, size, count)| pc == CODE && size == 20 && count == 18)
    );
}

#[cfg(feature = "packed-block-metadata")]
#[test]
fn selected_policy_is_scoped_and_actual_mode_follows_existing_vm() {
    let mut query = with_block_metadata(false, || {
        cpu(BenchGuest::default(), &[(STACK, 4096)]).unwrap()
    });
    let mut packed = with_block_metadata(true, || {
        cpu(BenchGuest::default(), &[(STACK, 4096)]).unwrap()
    });
    for c in [&mut query, &mut packed] {
        c.mem_map(CODE, 4096, Prot::ALL).unwrap();
        c.mem_write(CODE, &[0xb8, 42, 0, 0, 0, 0xc3]).unwrap();
    }
    reset_block_metadata_mode();
    assert_eq!(last_block_metadata_mode(), 0);
    with_block_metadata(true, || {
        assert_eq!(invoke(&mut query, CODE, &[], Stop::Return).unwrap(), 42)
    });
    assert_eq!(last_block_metadata_mode(), 1);
    with_block_metadata(false, || {
        assert_eq!(invoke(&mut packed, CODE, &[], Stop::Return).unwrap(), 42)
    });
    assert_eq!(last_block_metadata_mode(), 2);
    let _ = std::panic::catch_unwind(|| {
        with_block_metadata(false, || panic!("synthetic policy unwind"))
    });
    assert!(BLOCK_METADATA_REQUESTED.with(Cell::get));
}

//! Guest-side defer registry.
//!
//! IMPROVEMENT-PLAN §3.70 for Go, §3.73 for the other SDKs. A defer body is a
//! closure in the memory of the instance that registered it. The host runs
//! defers by invoking an export, and until now the only thing `cleat_defer`
//! carried across the boundary was a *description* — so the Rust SDK could
//! register a defer and the host could record it, and nothing anywhere could
//! ever run it. `HostCalls::cleat_defer` still exists and still does exactly
//! that; `HostCalls::defer_func` is the one that has a body.
//!
//! So the guest runs its own, in the instance that holds the closures, at the
//! moment the entry point finishes. `#[cleat_entry]`'s wrapper calls
//! `run_deferred` on the success and error paths but NOT on suspension — a
//! suspended workflow has not exited, and firing its cleanup at the first sleep
//! would release locks a workflow that is about to continue still holds.
//!
//! The two drains differ on purpose (ABI.md section 2.10c, cleat#4183), because
//! only one of them is ever resumed:
//!
//!   * the drain the GUEST runs (`run_deferred`, from `#[cleat_entry]`) STOPS at
//!     the first body that suspends: the bodies after it do not run and make no
//!     host calls in that drain. They are put back in the table. In an ordinary
//!     segment that segment is resumed, and the replay re-registers the table,
//!     so the suspending body finishes on the wake and the older bodies run
//!     after it, in LIFO order, once each. In a DEFER segment (the workflow was
//!     terminated) nothing resumes it; the host drain that follows on the same
//!     instance runs the left-over bodies once (measured 2026-12-14, cleat#4183);
//!   * the drain the HOST runs (`__cleat_run_deferred`) CONTINUES past a
//!     suspending body. Nothing resumes it, so stopping would consume cleanup
//!     that nobody will run.
//!
//! `__cleat_run_deferred` is the same loop, continuing past a suspension, exported for the host to call on a
//! workflow it KILLED — one stopped by the execution fence, the instruction
//! limit, or an unrecoverable runtime failure, which never reaches the wrapper.
//! See §3.35 phase 4 and engine/backend_wasmtime.go's runGuestDefersAfterKill.

use crate::CallError;
use std::cell::RefCell;

/// A registered defer: the host's ID, and the body to run.
///
/// The body returns `Result<(), CallError>` rather than `()`, and that is the
/// defer half of IMPROVEMENT-PLAN 3.87. It used to be `Box<dyn FnOnce()>`, with
/// two things riding on unwinding that `wasm32-wasip1` does not have:
///
///   * a body that SUSPENDED did so by panicking with the old `SuspendSentinel`,
///     and `run_deferred` re-raised it so `#[cleat_entry]` could see it;
///   * a body that FAILED was isolated by `catch_unwind` so the remaining
///     bodies still ran.
///
/// `panic=abort` means neither worked in a shipped guest: the first body to
/// panic aborted the instance, taking the other defers with it. Both are now
/// return values -- `Err(CallError::Suspended)` and `Err(CallError::Failed)` --
/// which is the only form that survives on this target.
///
/// **A defer body must still not `panic!`.** Nothing can catch it here; the
/// guest aborts. That is not a decision this SDK gets to make, and no amount of
/// care in `run_deferred` changes it -- return `Err` instead.
type DeferEntry = (String, Box<dyn FnOnce() -> Result<(), CallError>>);

thread_local! {
    /// Registered defer bodies, in registration order. WASM guests are
    /// single-threaded, so a thread-local is a module-global here.
    static DEFERS: RefCell<Vec<DeferEntry>> = RefCell::new(Vec::new());
}

/// Records a defer body under the ID the host minted for it.
///
/// The ID is not decorative: it is the same one the host recorded in the
/// workflow's deferrals map, so a body keyed by anything else would run but
/// could never be correlated with what the host thinks it registered.
pub fn register_defer(defer_id: String, f: Box<dyn FnOnce() -> Result<(), CallError>>) {
    DEFERS.with(|d| d.borrow_mut().push((defer_id, f)));
}

thread_local! {
    /// True while `run_deferred` is draining the table.
    ///
    /// IMPROVEMENT-PLAN §3.35 phase 4. Two things a defer body must not do,
    /// both measured 2026-09-02 before they were blocked, and both producing a
    /// workflow that reported SUCCESS with a durable record that could not be
    /// honoured:
    ///
    /// * registering another defer — the table is drained BEFORE the first body
    ///   runs, so the new entry lands in a table nobody walks again, while the
    ///   host has already written a durable `defer` event for it;
    /// * `continue_as_new` — the host records the event AND the wrapper reports
    ///   the already-decided result, so the worker stores `done` and the
    ///   continuation is silently never taken.
    ///
    /// Both guards run BEFORE the host call. Checking after would leave the
    /// durable event behind, which is the defect rather than the fix.
    static IN_DEFER_PHASE: std::cell::Cell<bool> = const { std::cell::Cell::new(false) };
}

/// Reports whether defer bodies are currently running.
pub fn in_defer_phase() -> bool {
    IN_DEFER_PHASE.with(|f| f.get())
}

/// The message both refusals carry.
pub fn defer_phase_refusal(what: &str) -> String {
    format!(
        "cleat: {what} is not allowed from inside a defer body: the defer table is \
         drained before the first body runs and the workflow's result is already \
         decided, so this would be recorded durably and never taken \
         (IMPROVEMENT-PLAN 3.35 phase 4)"
    )
}

/// Runs registered defer bodies in LIFO order and returns how many ran. This is
/// the drain the GUEST runs: `#[cleat_entry]` calls it after the workflow body
/// returned `Ok` or `Err` (ABI.md section 2.10c, rule R1).
///
/// The table is drained BEFORE the first body runs, which makes this
/// idempotent: a second call runs nothing. That matters because the host cannot
/// always tell whether the guest already ran its own defers, and cleanup that
/// runs twice releases a lock twice or refunds a charge twice.
///
/// LIFO is not cosmetic. A defer releases what the defer before it acquired, so
/// running them in registration order unwinds the workflow inside-out.
///
/// A body that returns `Err(CallError::Failed)` does not stop the others and
/// does not disturb the workflow's result, which is already decided by the time
/// this runs.
///
/// **A body that returns `Err(CallError::Suspended)` stops the drain.** The
/// bodies after it do not run, and none of their calls reaches the host in
/// that drain. They are left in the table. In an ordinary segment the segment
/// is resumed and the replay re-registers the table, so the suspending body
/// continues past its wait on the wake and the older bodies run after it. In a
/// defer segment (a terminated workflow) nothing resumes the guest drain, but
/// the host drain that follows on the same instance runs the left-over bodies
/// once. Continuing used to record the older bodies' calls behind a wait the
/// suspending body had not finished, and ran an older
/// cleanup while a newer one was mid-wait, which breaks LIFO. On the Rust
/// fixture's wake the suspending body's post-sleep call then never reached the
/// host (measured 2026-12-14, cleat#4183). `crate::mark_suspended` has already
/// been set by the host-call wrapper that produced the `Err`, so
/// `#[cleat_entry]` suspends the segment; treating it as a failure here would
/// complete a workflow the host has already recorded as suspended.
///
/// The trigger is the `Err(Suspended)` reaching this loop. A body that
/// discards its own `Err` is outside the rule, so `is_suspended()` is not
/// consulted here.
pub fn run_deferred() -> i64 {
    drain(true)
}

/// The one drain. `stop_at_suspend` is the difference between the two callers:
/// true for the guest's own drain, false for the host's.
fn drain(stop_at_suspend: bool) -> i64 {
    let mut taken: Vec<DeferEntry> = DEFERS.with(|d| d.borrow_mut().drain(..).collect());
    let mut ran = 0i64;

    // Set for the duration of the drain and cleared on EVERY exit -- a flag
    // left set would make the next segment's first defer_func refuse. Kept as a
    // guard struct rather than a pair of assignments: it costs nothing, and an
    // early return added to the loop later would otherwise leak the flag.
    // The host is told as well as the thread-local, and through the same
    // guard so the two cannot diverge on an early return. The host cannot
    // observe this boundary itself -- on the ordinary failure path the guest
    // drains its own table -- and without it a defer body's durable calls are
    // indistinguishable from the workflow body's in the recorded history.
    // cleat#1155.
    struct PhaseGuard;
    impl Drop for PhaseGuard {
        fn drop(&mut self) {
            IN_DEFER_PHASE.with(|f| f.set(false));
            crate::host_calls::set_defer_phase(false);
        }
    }
    IN_DEFER_PHASE.with(|f| f.set(true));
    crate::host_calls::set_defer_phase(true);
    let _phase = PhaseGuard;

    while let Some((_id, f)) = taken.pop() {
        ran += 1;
        // A failing body is isolated by ignoring its Err, which is all the
        // isolation this target allows: `catch_unwind` cannot help under
        // panic=abort. A suspending body ends the guest's drain with a `break`
        // (never a panic: this target aborts). The bodies not yet started are
        // PUT BACK in the table rather than dropped. In an ordinary segment the
        // instance ends and the replay on the wake re-registers the table, so
        // the put-back is never seen. In a defer segment (a terminated
        // workflow) the host drains this same instance next, finds them, and
        // runs them: nothing resumes that segment, so dropping them would lose
        // cleanup that ran before this change. The host's own drain carries on
        // past a suspending body.
        if matches!(f(), Err(CallError::Suspended)) && stop_at_suspend {
            DEFERS.with(|d| {
                let mut d = d.borrow_mut();
                // Anything registered during the drain stays AFTER the
                // unstarted bodies, so LIFO order is kept.
                let later = std::mem::take(&mut *d);
                *d = taken;
                d.extend(later);
            });
            break;
        }
    }
    ran
}

/// Lets the HOST drain the defer table, for workflows that never reach the
/// `#[cleat_entry]` wrapper that normally does it (ABI.md section 2.10c, rule
/// R2).
///
/// Safe to call on a guest that has already run its defers: the table is
/// drained, so a second call runs nothing and returns 0.
///
/// **This drain continues past a body that suspends.** Nothing resumes a host
/// drain, and the table has already been taken, so stopping would consume the
/// later bodies' cleanup with nobody left to run it. The residue is that the
/// suspending body's own work after its wait is not done: the signal unwound
/// the body.
///
/// A suspension raised by a body is discarded here, where `#[cleat_entry]`
/// acts on it. That difference is deliberate: the wrapper needs to know so its
/// segment suspends, but a workflow reached through this export is already dead
/// and has no segment left to suspend. Leaving the flag set would make the
/// host's cleanup call look like a suspension of a workflow that has already
/// finished.
///
/// The name cannot collide with a workflow entry point: `#[cleat_entry]`
/// exports use the Rust function's own name, and a leading double underscore is
/// reserved by convention here.
#[no_mangle]
pub extern "C" fn __cleat_run_deferred() -> i64 {
    let ran = drain(false);
    crate::clear_suspended();
    ran
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::cell::RefCell;
    use std::rc::Rc;

    /// Each test drains first, because DEFERS is a thread-local shared by every
    /// test on this thread. Without it a leftover body from another test runs
    /// here and the counts below are someone else's.
    ///
    /// The suspension flag is cleared for the same reason, and it matters more:
    /// it is global to the thread, so a test that suspends would otherwise
    /// leave every later test looking suspended.
    fn fresh() {
        DEFERS.with(|d| d.borrow_mut().clear());
        crate::clear_suspended();
    }

    /// A body that does its work and succeeds.
    fn ok(f: impl FnOnce() + 'static) -> Box<dyn FnOnce() -> Result<(), CallError>> {
        Box::new(move || {
            f();
            Ok(())
        })
    }

    #[test]
    fn runs_bodies_in_lifo_order() {
        fresh();
        let order = Rc::new(RefCell::new(Vec::new()));
        for name in ["first", "second", "third"] {
            let o = Rc::clone(&order);
            register_defer(name.to_string(), ok(move || o.borrow_mut().push(name)));
        }

        assert_eq!(run_deferred(), 3);
        // LIFO, not registration order. A defer releases what the one before it
        // acquired, so FIFO unwinds the workflow inside-out.
        assert_eq!(*order.borrow(), vec!["third", "second", "first"]);
    }

    #[test]
    fn draining_makes_a_second_run_a_no_op() {
        fresh();
        let runs = Rc::new(RefCell::new(0));
        let r = Rc::clone(&runs);
        register_defer("x".into(), ok(move || *r.borrow_mut() += 1));

        assert_eq!(run_deferred(), 1);
        assert_eq!(run_deferred(), 0, "the table was not drained");
        assert_eq!(
            *runs.borrow(),
            1,
            "cleanup ran twice; a lock would be released twice"
        );
    }

    /// IMPROVEMENT-PLAN 3.87. This was `a_panicking_body_does_not_stop_the_others`
    /// and it tested something the shipped guest could not do.
    ///
    /// A panicking body was isolated with `catch_unwind`, which works on the
    /// HOST target this test runs on and never worked on `wasm32-wasip1`, where
    /// `panic=abort` turns the first panicking defer into an aborted instance
    /// and the remaining bodies never run at all. The test passed and the
    /// property did not hold where it mattered.
    ///
    /// Failure is a return value now, which behaves the same on both targets.
    #[test]
    fn a_failing_body_does_not_stop_the_others() {
        fresh();
        let ran = Rc::new(RefCell::new(Vec::new()));
        let a = Rc::clone(&ran);
        register_defer("a".into(), ok(move || a.borrow_mut().push("a")));
        register_defer(
            "boom".into(),
            Box::new(|| Err(CallError::Failed("cleanup did not work".into()))),
        );
        let c = Rc::clone(&ran);
        register_defer("c".into(), ok(move || c.borrow_mut().push("c")));

        assert_eq!(run_deferred(), 3);
        // "c" is registered last so it runs first; "a" must still run after the
        // failing one between them.
        assert_eq!(*ran.borrow(), vec!["c", "a"]);
    }

    /// The two callers need OPPOSITE behaviour for a suspending defer, and this
    /// is the pair that pins the difference. `run_deferred` must leave the
    /// suspension VISIBLE so the `#[cleat_entry]` wrapper suspends the segment;
    /// clearing it there completes a workflow the host has already recorded as
    /// suspended.
    #[test]
    fn run_deferred_leaves_a_suspension_visible() {
        fresh();
        register_defer(
            "suspends".into(),
            Box::new(|| {
                crate::mark_suspended();
                Err(CallError::Suspended)
            }),
        );

        assert_eq!(run_deferred(), 1);
        assert!(
            crate::is_suspended(),
            "run_deferred hid the suspension. The entry point wrapper never \
             learns the segment suspended, so a suspended workflow is reported \
             as complete."
        );
        crate::clear_suspended();
    }

    /// ...and the host's export must clear it. A workflow reached through
    /// __cleat_run_deferred was killed and has no segment left to suspend, so a
    /// suspension left visible would make the host's cleanup call on a dead
    /// workflow look like a suspension.
    #[test]
    fn the_host_export_clears_a_suspension() {
        fresh();
        register_defer(
            "suspends".into(),
            Box::new(|| {
                crate::mark_suspended();
                Err(CallError::Suspended)
            }),
        );

        assert_eq!(__cleat_run_deferred(), 1);
        assert!(
            !crate::is_suspended(),
            "a suspension escaped __cleat_run_deferred and would report a \
             workflow that is already dead as merely suspended"
        );
    }

    /// Registers a, a suspending body, and c; c runs first (LIFO).
    fn register_a_suspender_and_two_others(ran: &Rc<RefCell<Vec<&'static str>>>) {
        let a = Rc::clone(ran);
        register_defer("a".into(), ok(move || a.borrow_mut().push("a")));
        register_defer(
            "suspends".into(),
            Box::new(|| {
                crate::mark_suspended();
                Err(CallError::Suspended)
            }),
        );
        let c = Rc::clone(ran);
        register_defer("c".into(), ok(move || c.borrow_mut().push("c")));
    }

    /// R1 (ABI.md section 2.10c): the guest's drain stops at the body that
    /// suspends, and `a` is NOT run in this segment. It stays in the table so a
    /// defer segment's host drain, which runs next on the same instance, still
    /// runs it exactly once (the termination path). An ordinary segment ends
    /// the instance and the replay re-registers it.
    #[test]
    fn the_guest_drain_stops_after_a_suspending_body() {
        fresh();
        let ran = Rc::new(RefCell::new(Vec::new()));
        register_a_suspender_and_two_others(&ran);

        assert_eq!(run_deferred(), 2);
        assert_eq!(*ran.borrow(), vec!["c"]);
        assert!(crate::is_suspended());
        // The unstarted body was kept: the host drain that follows a suspended
        // defer segment runs it once, and a second host drain finds nothing.
        assert_eq!(__cleat_run_deferred(), 1);
        assert_eq!(*ran.borrow(), vec!["c", "a"]);
        assert_eq!(__cleat_run_deferred(), 0, "the kept body ran twice");
    }

    /// R2: the host's drain continues. The table is drained BEFORE the first
    /// body runs and nothing resumes it, so a body skipped here is never run.
    #[test]
    fn the_host_drain_continues_past_a_suspending_body() {
        fresh();
        let ran = Rc::new(RefCell::new(Vec::new()));
        register_a_suspender_and_two_others(&ran);

        assert_eq!(__cleat_run_deferred(), 3);
        assert_eq!(*ran.borrow(), vec!["c", "a"]);
        assert!(!crate::is_suspended());
    }

    /// The trigger is the `Err(Suspended)` reaching the loop, not the flag. A
    /// body that sets the flag and discards its own suspension handles it
    /// itself, which is outside the rule, so the guest drain does not stop.
    #[test]
    fn a_body_that_discards_its_suspension_does_not_stop_the_guest_drain() {
        fresh();
        let ran = Rc::new(RefCell::new(Vec::new()));
        let a = Rc::clone(&ran);
        register_defer("a".into(), ok(move || a.borrow_mut().push("a")));
        register_defer(
            "discards".into(),
            Box::new(|| {
                crate::mark_suspended();
                Ok(())
            }),
        );
        let c = Rc::clone(&ran);
        register_defer("c".into(), ok(move || c.borrow_mut().push("c")));

        assert_eq!(run_deferred(), 3);
        assert_eq!(*ran.borrow(), vec!["c", "a"]);
        crate::clear_suspended();
    }

    #[test]
    fn the_host_export_is_safe_on_an_empty_table() {
        fresh();
        assert_eq!(__cleat_run_deferred(), 0);
    }
}

#[cfg(test)]
mod phase_tests {
    use super::*;
    use std::cell::RefCell;

    thread_local! {
        static LOG: RefCell<Vec<&'static str>> = const { RefCell::new(Vec::new()) };
    }

    /// IMPROVEMENT-PLAN 3.35 phase 4: the flag is set while bodies run.
    ///
    /// Asserted from inside a body rather than from outside, because outside is
    /// exactly where it is always false and a test that checked there would
    /// pass against a flag that is never set at all.
    #[test]
    fn in_defer_phase_is_true_while_a_body_runs() {
        LOG.with(|l| l.borrow_mut().clear());
        DEFERS.with(|d| d.borrow_mut().clear());
        register_defer(
            "d1".to_string(),
            Box::new(|| {
                LOG.with(|l| {
                    l.borrow_mut().push(if in_defer_phase() {
                        "inside"
                    } else {
                        "NOT-inside"
                    })
                });
                Ok(())
            }),
        );
        assert!(!in_defer_phase(), "the flag must be clear before the drain");
        assert_eq!(run_deferred(), 1);
        LOG.with(|l| assert_eq!(l.borrow().as_slice(), &["inside"]));
        assert!(
            !in_defer_phase(),
            "the flag must be clear after the drain, or the next segment's \
             first defer_func would be refused"
        );
    }

    /// An early stop leaves through the same guard, so the flag is clear after it.
    #[test]
    fn the_flag_is_cleared_when_the_guest_drain_stops_early() {
        DEFERS.with(|d| d.borrow_mut().clear());
        register_defer("later".to_string(), Box::new(|| Ok(())));
        register_defer(
            "suspends".to_string(),
            Box::new(|| {
                crate::mark_suspended();
                Err(CallError::Suspended)
            }),
        );
        assert_eq!(run_deferred(), 1);
        assert!(!in_defer_phase());
        crate::clear_suspended();
    }

    /// The guard clears the flag even when a body fails, which is the case a
    /// pair of plain assignments around the loop would get wrong.
    #[test]
    fn the_flag_is_cleared_even_when_a_body_fails() {
        DEFERS.with(|d| d.borrow_mut().clear());
        register_defer(
            "d1".to_string(),
            Box::new(|| Err(CallError::Failed("cleanup did not work".into()))),
        );
        assert_eq!(run_deferred(), 1);
        assert!(!in_defer_phase());
    }
}

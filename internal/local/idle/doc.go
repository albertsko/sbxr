// Package idle models host VM activity, automatic idle shutdown, and shared wake attempts.
//
// The package owns no VM, guest, disk, or network I/O. Callers apply the
// returned lifecycle effects after releasing their admission lock, then feed
// the result back into the model.
//
// The stop linearization order is:
//
//  1. Acquire every host activity lease before asynchronous dispatch.
//  2. On [EffectPrepareIdleStop], perform guest preparation without holding
//     the host admission lock.
//  3. After preparation, hold that lock and call [Tracker.TryCommitStop] with
//     the exact candidate snapshot and transition. A failed comparison requires
//     guest abort. After abort succeeds, hold the lock and call
//     [Tracker.Reopen]. Report [EventStopAbortFinished] success only after the
//     transition-scoped reopen completes.
//  4. Feed the accepted fence and closed snapshot to [Transition]. Persist the
//     idle-stop intent on [EffectPersistIdleStop], then report that result.
//  5. On [EffectCommitIdleStop], hold the admission lock and call
//     [Tracker.SealStop]. Reconcile instead if sealing fails.
//  6. Send the conditional guest commit only after the exact stop is sealed.
//
// Once host admission closes, an uncertain abort or commit stays closed and
// reconciles. It never reopens admission or starts another runtime from an old
// idle proof.
//
// A wake persists desired-running intent on [EffectPersistWake] before
// [EffectStartWake]. A ready result must confirm the current configuration
// revision and a complete, accepting host snapshot. An uncertain result returns
// [EffectReconcileWake] and stays waking, so another attempt cannot spawn a
// duplicate runtime. After reconciliation proves no process exists, report
// [EventRuntimeOff] with the exact wake transition before starting another
// attempt. Allocate each leader with [WakeGroup.Join] and the lifecycle's
// current transition ID so stop and wake IDs share one monotonic order.
package idle

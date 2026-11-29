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
//     the exact candidate snapshot. A failed comparison requires guest abort.
//  4. Feed the accepted fence and closed snapshot to [Transition]. Persist the
//     idle-stop intent on [EffectPersistIdleStop], then report that result.
//  5. Send the conditional guest commit only on [EffectCommitIdleStop].
//
// Once host admission closes, an uncertain commit stays closed and reconciles.
// It never reopens admission or starts another runtime from an old idle proof.
package idle

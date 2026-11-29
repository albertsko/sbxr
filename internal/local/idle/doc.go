// Package idle models host VM activity, automatic idle shutdown, and shared wake attempts.
//
// The package owns no VM, guest, disk, or network I/O. Callers apply the
// returned lifecycle effects after releasing their admission lock, then feed
// the result back into the model.
package idle

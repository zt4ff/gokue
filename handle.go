package gokue

import (
	"context"

	"github.com/zt4ff/gokue/v2/internal/dispatcher"
	jobpkg "github.com/zt4ff/gokue/v2/job"
)

// JobID identifies one submitted job.
type JobID = jobpkg.ID

var (
	// ErrCancelled is the outcome of a job cancelled with Cancel. A running
	// job sees it as the cause of its context's cancellation
	// (context.Cause).
	ErrCancelled = dispatcher.ErrCancelled
	// ErrDuplicate is returned when a job with the same IdempotencyKey was
	// accepted within its TTL. Enqueue and TryEnqueue then also return a
	// Handle following that earlier job, when it can still be followed.
	ErrDuplicate = dispatcher.ErrDuplicate
	// ErrJobNotFound is returned by Cancel when the queue holds no
	// unfinished job with the ID, including jobs that already finished.
	ErrJobNotFound = dispatcher.ErrJobNotFound
	// ErrDropped is the outcome of a job dropped during shutdown before it
	// ran.
	ErrDropped = dispatcher.ErrDropped
)

// RemoteError is the outcome, seen by Handle.Wait, of a persistent job whose
// final attempt ran in another process. Only the error message is stored.
type RemoteError = dispatcher.RemoteError

// Handle follows one job accepted by Enqueue or TryEnqueue.
type Handle struct {
	ctl *dispatcher.Control
	q   *Queue
}

// ID is the job's ID. For persistent queues it is the record's ID, as shown
// by DeadJobs.
func (h *Handle) ID() JobID { return h.ctl.ID() }

// Wait blocks until the job finishes or ctx is done. It returns nil if the
// job succeeded, ErrCancelled if it was cancelled, ErrDropped if shutdown
// dropped it before it ran, ctx.Err() if ctx ended first, and otherwise the
// job's final error. For a persistent job whose final attempt ran in another
// process, that error is a *RemoteError; Wait polls the store every
// PollInterval to notice it.
func (h *Handle) Wait(ctx context.Context) error { return h.ctl.Wait(ctx) }

// Cancel cancels the job; see Queue.Cancel.
func (h *Handle) Cancel(ctx context.Context) error { return h.q.Cancel(ctx, h.ID()) }

// Enqueue is Submit that also returns a Handle to wait for or cancel the
// job. It blocks while the queue is full, like Submit.
func (q *Queue) Enqueue(ctx context.Context, task Job, opts ...SubmitOption) (*Handle, error) {
	return q.enqueue(ctx, task, false, opts)
}

// TryEnqueue is TrySubmit that also returns a Handle. It returns
// ErrQueueFull instead of blocking.
func (q *Queue) TryEnqueue(ctx context.Context, task Job, opts ...SubmitOption) (*Handle, error) {
	return q.enqueue(ctx, task, true, opts)
}

func (q *Queue) enqueue(ctx context.Context, task Job, try bool, opts []SubmitOption) (*Handle, error) {
	t, err := q.task(ctx, task, opts)
	if err != nil {
		return nil, err
	}
	ctl, err := q.dispatcher.SubmitControl(ctx, t, try)
	if ctl == nil {
		return nil, err
	}
	return &Handle{ctl: ctl, q: q}, err
}

// Cancel cancels the unfinished job id:
//
//   - A queued, delayed or retry-waiting job does not run again.
//   - A running attempt has its context cancelled, with cause ErrCancelled.
//     If it then returns an error, the job is not retried; if it returns nil
//     it counts as succeeded.
//
// The job's outcome is ErrCancelled and Stats().Cancelled counts it.
// Cancelling a job twice is harmless. Cancel returns ErrJobNotFound if no
// unfinished job has this ID. In-memory queues only know jobs submitted with
// Enqueue or TryEnqueue; persistent queues can cancel any pending or running
// record, and a job running in another process stops at that process's next
// heartbeat (within Lease/3).
func (q *Queue) Cancel(ctx context.Context, id JobID) error {
	if q == nil {
		return ErrNilQueue
	}
	return q.dispatcher.Cancel(ctx, id)
}

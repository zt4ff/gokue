package dispatcher

import (
	"container/heap"
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/zt4ff/gokue/v2/backend"
	"github.com/zt4ff/gokue/v2/internal/logger"
	"github.com/zt4ff/gokue/v2/job"
)

var (
	// ErrCancelled is the outcome of a job cancelled with Cancel.
	ErrCancelled = errors.New("job cancelled")
	// ErrJobNotFound is returned by Cancel when the queue holds no unfinished
	// job with the given ID, including jobs that already finished.
	ErrJobNotFound = errors.New("no unfinished job with this id")
	// ErrDropped is the outcome of a job dropped during shutdown before it
	// ran.
	ErrDropped = errors.New("job dropped during shutdown")
)

// Control follows one job: it carries cancellation into the running attempt
// and records the job's final outcome for Wait.
type Control struct {
	d       *Dispatcher
	id      job.ID
	savedAt time.Time

	mu        sync.Mutex
	cancelled bool
	cancel    context.CancelCauseFunc // set while an attempt runs here
	finished  bool
	err       error
	done      chan struct{}
}

func newControl(d *Dispatcher, id job.ID) *Control {
	return &Control{d: d, id: id, savedAt: time.Now(), done: make(chan struct{})}
}

// ID is the job's ID.
func (c *Control) ID() job.ID { return c.id }

// begin derives the context of one attempt, cancelled when the job is.
func (c *Control) begin(parent context.Context) (context.Context, func()) {
	if c == nil {
		return parent, func() {}
	}
	ctx, cancel := context.WithCancelCause(parent)
	c.mu.Lock()
	if c.cancelled {
		cancel(ErrCancelled)
	}
	c.cancel = cancel
	c.mu.Unlock()
	return ctx, func() {
		c.mu.Lock()
		c.cancel = nil
		c.mu.Unlock()
		cancel(nil)
	}
}

// requestCancel marks the job cancelled and cancels its running attempt.
// ok is false if the job already finished; running reports that an attempt
// is executing in this process.
func (c *Control) requestCancel() (ok, running bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	// An attempt can still run after Wait saw the outcome in the store.
	if c.cancel != nil {
		c.cancelled = true
		c.cancel(ErrCancelled)
		return true, true
	}
	if c.finished {
		return false, false
	}
	c.cancelled = true
	return true, false
}

func (c *Control) isCancelled() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cancelled
}

// finish records the job's outcome once and forgets the job.
func (c *Control) finish(err error) {
	if c == nil {
		return
	}
	c.mu.Lock()
	if c.finished {
		c.mu.Unlock()
		return
	}
	c.finished, c.err = true, err
	close(c.done)
	c.mu.Unlock()
	c.d.live.CompareAndDelete(c.id, c)
}

// Done is closed once the outcome is known in this process. For persistent
// jobs finished by another process, use Wait.
func (c *Control) Done() <-chan struct{} { return c.done }

// Wait blocks until the job finishes or ctx is done. It returns nil if the
// job succeeded, ErrCancelled if it was cancelled, ErrDropped if it was
// dropped during shutdown, and otherwise the job's final error. Persistent
// queues also poll the store, so jobs finished by another process are seen.
func (c *Control) Wait(ctx context.Context) error {
	if ctx == nil {
		return ErrNilCtx
	}
	if c.d.store == nil {
		select {
		case <-c.done:
			return c.err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	ticker := time.NewTicker(c.d.cfg.PollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-c.done:
			return c.err
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
		if err, ok := c.d.storedOutcome(ctx, c.id); ok {
			c.finish(err)
			return c.Err()
		}
	}
}

// Err is the recorded outcome; only meaningful once Done is closed.
func (c *Control) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// storedOutcome reads the outcome of a finished record. ok is false while
// the job is unfinished or the store cannot be read.
func (d *Dispatcher) storedOutcome(ctx context.Context, id job.ID) (err error, ok bool) {
	rec, err := d.store.Get(ctx, id)
	switch {
	case errors.Is(err, backend.ErrNotFound):
		return fmt.Errorf("%w: %s", ErrJobNotFound, id), true
	case err != nil:
		return nil, false
	}
	switch rec.Status {
	case backend.StatusSucceeded:
		return nil, true
	case backend.StatusCancelled:
		return ErrCancelled, true
	case backend.StatusFailed:
		return &RemoteError{ID: id, Msg: rec.LastError}, true
	}
	return nil, false
}

// RemoteError is the outcome of a persistent job whose final attempt ran
// in another process: only its error message survives in the store.
type RemoteError struct {
	ID  job.ID
	Msg string
}

func (e *RemoteError) Error() string { return fmt.Sprintf("job %s failed: %s", e.ID, e.Msg) }

// SubmitControl is Submit, or TrySubmit if try is set, that returns a
// Control for the accepted job.
func (d *Dispatcher) SubmitControl(ctx context.Context, task Task, try bool) (*Control, error) {
	if task.Key != "" && d.store != nil {
		task.ID = KeyID(task.Key)
	}
	if task.ID == "" {
		id, err := newJobID()
		if err != nil {
			return nil, err
		}
		task.ID = id
	}
	c := newControl(d, task.ID)
	task.ctl = c
	if v, loaded := d.live.LoadOrStore(task.ID, c); loaded {
		// Only a keyed persistent job can reuse an ID: an unfinished job in
		// this process already holds the key.
		return v.(*Control), d.rejectDuplicate(task.Name)
	}
	var err error
	if try {
		err = d.TrySubmit(ctx, task)
	} else {
		err = d.Submit(ctx, task)
	}
	if err != nil {
		d.live.CompareAndDelete(task.ID, c)
		if errors.Is(err, ErrDuplicate) {
			return d.duplicateControl(task.Key), err
		}
		return nil, err
	}
	return c, nil
}

// Cancel cancels the unfinished job id. A queued, delayed or retrying job
// does not run again; a running attempt has its context cancelled with
// cause ErrCancelled, and a failure after that does not retry. Cancelling
// twice is harmless. It returns ErrJobNotFound if no unfinished job has
// this ID; in-memory queues only know jobs submitted with a handle.
func (d *Dispatcher) Cancel(ctx context.Context, id job.ID) error {
	if ctx == nil {
		return ErrNilCtx
	}
	if d.store != nil {
		return d.cancelStored(ctx, id)
	}
	v, ok := d.live.Load(id)
	if !ok {
		return fmt.Errorf("%w: %s", ErrJobNotFound, id)
	}
	ok, running := v.(*Control).requestCancel()
	if !ok {
		return fmt.Errorf("%w: %s", ErrJobNotFound, id)
	}
	if !running {
		// The scheduler drops it if it holds it; otherwise the worker or
		// scheduler that next sees it does.
		select {
		case d.cancels <- id:
		case <-d.quit:
		case <-ctx.Done():
		}
	}
	return nil
}

// cancelStored marks a pending or running record cancelled. A worker in
// this process running it is cancelled directly; one in another process
// sees the change at its next heartbeat.
func (d *Dispatcher) cancelStored(ctx context.Context, id job.ID) error {
	for {
		rec, err := d.store.Get(ctx, id)
		if errors.Is(err, backend.ErrNotFound) {
			return fmt.Errorf("%w: %s", ErrJobNotFound, id)
		}
		if err != nil {
			return err
		}
		if rec.Status != backend.StatusPending && rec.Status != backend.StatusRunning {
			return fmt.Errorf("%w: job %s is %s", ErrJobNotFound, id, rec.Status)
		}
		var ctl *Control
		if v, ok := d.live.Load(id); ok {
			ctl = v.(*Control)
			if _, running := ctl.requestCancel(); running {
				return nil // runRecord saves the cancellation
			}
		}
		now := time.Now().UTC()
		rec.Status = backend.StatusCancelled
		rec.FinishedAt = &now
		rec.LastError = ErrCancelled.Error()
		err = d.store.Update(ctx, rec)
		if errors.Is(err, backend.ErrConflict) {
			continue // claimed or heartbeat in between; look again
		}
		if err != nil {
			return err
		}
		if ctl != nil {
			ctl.finish(ErrCancelled)
		}
		d.local.Delete(id)
		d.collector.RecordCancelled(string(rec.Name))
		logger.LogJobCancelled(d.logger, string(rec.Name), int(rec.Attempts))
		return nil
	}
}

// finishCancelled ends an in-memory task that was cancelled.
func (d *Dispatcher) finishCancelled(t Task) {
	d.releaseSlot(&t)
	d.collector.RecordCancelled(t.Name)
	logger.LogJobCancelled(d.logger, t.Name, t.attempt)
	t.ctl.finish(ErrCancelled)
	d.work.Done()
}

// dropCancelled removes the cancelled task id from the scheduler's queues.
func (d *Dispatcher) dropCancelled(q *queues, id job.ID) {
	take := func(t Task) {
		d.count(&t, gaugeNone)
		d.finishCancelled(t)
	}
	for i := range q.delayed {
		if q.delayed[i].ID == id {
			take(heap.Remove(&q.delayed, i).(Task))
			return
		}
	}
	for i := range q.ready {
		if q.ready[i].ID == id {
			take(heap.Remove(&q.ready, i).(Task))
			return
		}
	}
	for name, ts := range q.parked {
		for i := range ts {
			if ts[i].ID == id {
				t := ts[i]
				ts = append(ts[:i], ts[i+1:]...)
				if len(ts) == 0 {
					delete(q.parked, name)
				} else {
					q.parked[name] = ts
				}
				take(t)
				return
			}
		}
	}
}

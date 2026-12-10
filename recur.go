package gokue

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// ErrRecurringExists is returned by Recur when the queue already has a
// running recurring job with the same name.
var ErrRecurringExists = errors.New("recurring job already exists")

// recurKeyTTL is how long a persistent queue remembers a recurring run, so
// that other processes firing the same run see it as a duplicate.
const recurKeyTTL = 24 * time.Hour

// Recurring is a job submitted on a Schedule by Queue.Recur.
type Recurring struct {
	name   string
	cancel context.CancelFunc
	done   chan struct{}

	mu   sync.Mutex
	next time.Time
}

// Name is the name passed to Recur.
func (r *Recurring) Name() string { return r.name }

// Next is the next run time, or the zero time once stopped or when the
// schedule has no more runs.
func (r *Recurring) Next() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.next
}

// Stop stops submitting new runs and waits for the scheduling goroutine to
// exit. Runs already submitted are not affected. Stop is idempotent.
func (r *Recurring) Stop() {
	r.cancel()
	<-r.done
}

func (r *Recurring) setNext(t time.Time) {
	r.mu.Lock()
	r.next = t
	r.mu.Unlock()
}

// clock is the time source of recurring jobs, replaced in tests.
type clock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

type realClock struct{}

func (realClock) Now() time.Time                         { return time.Now() }
func (realClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// Recur submits job at every run time of s until the Recurring is stopped
// or the queue is closed, with opts applied to each run. A run that would
// fall while the previous submission is still blocked on a full queue is
// skipped, not queued up. name identifies the recurring job and must be
// unique among this queue's running recurring jobs.
//
// On a persistent queue, every process can call Recur with the same name and
// schedule: each run is saved under an idempotency key made of the name and
// the run time, so it runs once however many processes fire it, as long as
// their clocks agree to within the run interval. Runs missed while no
// process was running are not made up.
func (q *Queue) Recur(name string, s Schedule, job Job, opts ...SubmitOption) (*Recurring, error) {
	if q == nil {
		return nil, ErrNilQueue
	}
	if name == "" {
		return nil, fmt.Errorf("%w: recurring job needs a name", ErrInvalidTask)
	}
	if s == nil {
		return nil, fmt.Errorf("%w: nil schedule", ErrInvalidSchedule)
	}
	if job == nil {
		return nil, ErrNilJob
	}
	if q.closed.Load() {
		return nil, ErrClosed
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := &Recurring{name: name, cancel: cancel, done: make(chan struct{})}

	q.recurMu.Lock()
	if q.recurring == nil {
		q.recurring = make(map[string]*Recurring)
	}
	if _, ok := q.recurring[name]; ok {
		q.recurMu.Unlock()
		cancel()
		return nil, fmt.Errorf("%w: %s", ErrRecurringExists, name)
	}
	q.recurring[name] = r
	q.recurMu.Unlock()

	r.setNext(s.Next(q.clockNow()))
	go q.recur(ctx, r, s, job, opts)
	return r, nil
}

func (q *Queue) clockNow() time.Time { return q.clockOrReal().Now() }

func (q *Queue) clockOrReal() clock {
	if q.clock != nil {
		return q.clock
	}
	return realClock{}
}

func (q *Queue) recur(ctx context.Context, r *Recurring, s Schedule, job Job, opts []SubmitOption) {
	defer func() {
		r.setNext(time.Time{})
		q.recurMu.Lock()
		if q.recurring[r.name] == r {
			delete(q.recurring, r.name)
		}
		q.recurMu.Unlock()
		close(r.done)
	}()
	c := q.clockOrReal()
	persistent := q.dispatcher.Persistent()
	for {
		at := r.Next()
		if at.IsZero() {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-c.After(at.Sub(c.Now())):
		}
		runOpts := opts
		if persistent {
			key := "gokue:recur:" + r.name + ":" + at.UTC().Format(time.RFC3339Nano)
			runOpts = append(append([]SubmitOption(nil), opts...), IdempotencyKey(key, recurKeyTTL))
		}
		err := q.Submit(ctx, job, runOpts...)
		if errors.Is(err, ErrClosed) {
			return
		}
		// Skip runs that passed while Submit was blocked.
		r.setNext(s.Next(maxTime(at, c.Now())))
	}
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// stopRecurring stops every recurring job, before the queue closes.
func (q *Queue) stopRecurring() {
	q.recurMu.Lock()
	all := make([]*Recurring, 0, len(q.recurring))
	for _, r := range q.recurring {
		all = append(all, r)
	}
	q.recurMu.Unlock()
	for _, r := range all {
		r.Stop()
	}
}

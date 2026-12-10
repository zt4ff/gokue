// Package stats provides statistics collection for the gokue job queue.
package stats

import (
	"sync"
	"sync/atomic"
	"time"
)

// Collector tracks queue activity without taking locks on the hot path using atomic operations.
type Collector struct {
	// enqueued counts the number of jobs enqueued.
	enqueued atomic.Uint64
	// processed counts the number of jobs successfully processed.
	processed atomic.Uint64
	// failed counts the number of jobs that failed after all retries.
	failed atomic.Uint64
	// retried counts the number of job retry attempts.
	retried atomic.Uint64
	// dropped counts the number of jobs dropped (queue full or cancelled).
	dropped atomic.Uint64
	// retryPredicatesFailed counts the number of jobs that failed a retry predicate function.
	retryPredicatesFailed atomic.Uint64
	// cancelled counts the number of jobs cancelled before they finished.
	cancelled atomic.Uint64
	// jobs maps a job name to its *jobCounters.
	jobs sync.Map
}

type jobCounters struct {
	enqueued, processed, failed, retried, dropped, retryPredicatesFailed, cancelled atomic.Uint64
	totalNanos, maxNanos                                                            atomic.Int64
}

func (c *Collector) job(name string) *jobCounters {
	if v, ok := c.jobs.Load(name); ok {
		return v.(*jobCounters)
	}
	v, _ := c.jobs.LoadOrStore(name, &jobCounters{})
	return v.(*jobCounters)
}

func (j *jobCounters) observe(d time.Duration) {
	n := int64(d)
	j.totalNanos.Add(n)
	for {
		cur := j.maxNanos.Load()
		if n <= cur || j.maxNanos.CompareAndSwap(cur, n) {
			return
		}
	}
}

// JobSnapshot is a point-in-time capture of the statistics of one job name.
// The counters have the same meaning as in Snapshot.
type JobSnapshot struct {
	Enqueued              uint64
	Processed             uint64
	Failed                uint64
	Retried               uint64
	Dropped               uint64
	RetryPredicatesFailed uint64
	Cancelled             uint64
	// TotalDuration and MaxDuration cover finished jobs (Processed plus
	// Failed), from the start of the first attempt to the final outcome,
	// including retry backoff.
	TotalDuration time.Duration
	MaxDuration   time.Duration
}

// AvgDuration is the mean duration of finished jobs, or 0 if none finished.
func (s JobSnapshot) AvgDuration() time.Duration {
	n := s.Processed + s.Failed
	if n == 0 {
		return 0
	}
	return s.TotalDuration / time.Duration(n)
}

// Snapshot represents a point-in-time capture of queue statistics.
type Snapshot struct {
	// Enqueued is the total number of jobs enqueued.
	Enqueued uint64
	// Processed is the total number of jobs successfully processed.
	Processed uint64
	// Failed is the total number of jobs that failed after all retries.
	Failed uint64
	// Retried is the total number of job retry attempts.
	Retried uint64
	// Dropped is the total number of jobs dropped.
	Dropped uint64
	// RetryPredicatesFailed is the total number of job that failed a retry predicate function.
	RetryPredicatesFailed uint64
	// Cancelled is the total number of jobs cancelled before they finished.
	Cancelled uint64

	// QueueDepth is the number of jobs currently waiting in the queue.
	// It is a live gauge filled in by Dispatcher.Stats and Queue.Stats.
	QueueDepth int
	// Scheduled is the number of in-memory jobs waiting for their run time:
	// delayed jobs and retries waiting for their backoff. Live gauge; always
	// 0 for persistent queues, whose scheduled jobs stay in the store.
	Scheduled int
	// Running is the number of jobs currently being executed. Jobs waiting
	// between retry attempts are counted in Scheduled instead. Live gauge.
	Running int
	// IdleWorkers is the number of live workers not currently running a job.
	// Live gauge.
	IdleWorkers int
}

// NewCollector creates and returns a new Collector initialized with zero values.
func NewCollector() *Collector {
	return &Collector{}
}

// IncEnqueued increments the enqueued counter.
func (c *Collector) IncEnqueued() {
	c.enqueued.Add(1)
}

// IncProcessed increments the processed counter.
func (c *Collector) IncProcessed() {
	c.processed.Add(1)
}

// IncFailed increments the failed counter.
func (c *Collector) IncFailed() {
	c.failed.Add(1)
}

// IncRetried increments the retried counter.
func (c *Collector) IncRetried() {
	c.retried.Add(1)
}

// IncDropped increments the dropped counter.
func (c *Collector) IncDropped() {
	c.dropped.Add(1)
}

// IncRetryPredicatesFailed increments the retryPredicatesFailed counter
func (c *Collector) IncRetryPredicatesFailed() {
	c.retryPredicatesFailed.Add(1)
}

// Snapshot returns a snapshot of the current statistics.
func (c *Collector) Snapshot() Snapshot {
	return Snapshot{
		Enqueued:              c.enqueued.Load(),
		Processed:             c.processed.Load(),
		Failed:                c.failed.Load(),
		Retried:               c.retried.Load(),
		Dropped:               c.dropped.Load(),
		RetryPredicatesFailed: c.retryPredicatesFailed.Load(),
		Cancelled:             c.cancelled.Load(),
	}
}

// RecordEnqueued counts an enqueued job, in total and for name.
func (c *Collector) RecordEnqueued(name string) {
	c.IncEnqueued()
	c.job(name).enqueued.Add(1)
}

// RecordProcessed counts a job that succeeded after d, in total and for name.
func (c *Collector) RecordProcessed(name string, d time.Duration) {
	c.IncProcessed()
	j := c.job(name)
	j.processed.Add(1)
	j.observe(d)
}

// RecordFailed counts a job that failed for good after d, in total and for
// name.
func (c *Collector) RecordFailed(name string, d time.Duration) {
	c.IncFailed()
	j := c.job(name)
	j.failed.Add(1)
	j.observe(d)
}

// RecordRetried counts a retry attempt, in total and for name.
func (c *Collector) RecordRetried(name string) {
	c.IncRetried()
	c.job(name).retried.Add(1)
}

// RecordDropped counts a dropped job, in total and for name.
func (c *Collector) RecordDropped(name string) {
	c.IncDropped()
	c.job(name).dropped.Add(1)
}

// RecordRetryPredicateFailed counts a job refused by a retry predicate, in
// total and for name. The job's failure is recorded separately.
func (c *Collector) RecordRetryPredicateFailed(name string) {
	c.IncRetryPredicatesFailed()
	c.job(name).retryPredicatesFailed.Add(1)
}

// RecordCancelled counts a cancelled job, in total and for name.
func (c *Collector) RecordCancelled(name string) {
	c.cancelled.Add(1)
	c.job(name).cancelled.Add(1)
}

// JobSnapshots returns the statistics of every job name recorded so far.
// Only the Record methods update them; the Inc methods count totals only.
func (c *Collector) JobSnapshots() map[string]JobSnapshot {
	out := make(map[string]JobSnapshot)
	c.jobs.Range(func(k, v any) bool {
		j := v.(*jobCounters)
		out[k.(string)] = JobSnapshot{
			Enqueued:              j.enqueued.Load(),
			Processed:             j.processed.Load(),
			Failed:                j.failed.Load(),
			Retried:               j.retried.Load(),
			Dropped:               j.dropped.Load(),
			RetryPredicatesFailed: j.retryPredicatesFailed.Load(),
			Cancelled:             j.cancelled.Load(),
			TotalDuration:         time.Duration(j.totalNanos.Load()),
			MaxDuration:           time.Duration(j.maxNanos.Load()),
		}
		return true
	})
	return out
}
